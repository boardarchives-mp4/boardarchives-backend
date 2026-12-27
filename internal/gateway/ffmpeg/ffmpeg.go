// Package ffmpeg inspects and converts videos with the ffmpeg command line.
package ffmpeg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"
)

type Tool struct{}

var _ usecase.MediaTool = Tool{}

// Uploaded files are untrusted. Only the MP4/MOV reader is allowed, on local
// files: playlist formats could otherwise make ffmpeg read other files or URLs.
var safeInput = []string{"-protocol_whitelist", "file", "-f", "mov"}

const (
	maxInputSide = 8192

	// Instagram's limits for Reels.
	maxOutputSide = 1920
	minFrameRate  = 23
	maxFrameRate  = 60
	maxFileBits   = 280_000_000 * 8 // Instagram accepts 300 MB

	audioBitrate    = 128_000
	maxVideoBitrate = 10_000_000 // Instagram accepts 25 Mbps
)

type exitError struct {
	tool, stderr string
	err          error
}

func (e *exitError) Error() string { return fmt.Sprintf("%s: %v: %s", e.tool, e.err, e.stderr) }
func (e *exitError) Unwrap() error { return e.err }

func run(ctx context.Context, tool string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s: %w", tool, ctx.Err())
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = "…" + strings.ToValidUTF8(msg[len(msg)-500:], "")
		}
		return nil, &exitError{tool, msg, err}
	}
	return stdout.Bytes(), nil
}

type probeOutput struct {
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
	Streams []struct {
		Type          string `json:"codec_type"`
		Codec         string `json:"codec_name"`
		Width         int    `json:"width"`
		Height        int    `json:"height"`
		Duration      string `json:"duration"`
		FrameRate     string `json:"avg_frame_rate"`
		ColorTransfer string `json:"color_transfer"`
		Disposition   struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
		SideData []struct {
			Rotation float64 `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
}

func (Tool) Probe(ctx context.Context, path string) (usecase.MediaInfo, error) {
	var info usecase.MediaInfo
	args := slices.Concat([]string{"-v", "error"}, safeInput,
		[]string{"-show_format", "-show_streams", "-of", "json", path})
	raw, err := run(ctx, "ffprobe", args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return info, domain.Permanent("the file is not a readable MP4 or MOV video")
	}
	if err != nil {
		return info, err // ffprobe missing or killed
	}
	var out probeOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return info, fmt.Errorf("ffprobe: %w", err)
	}
	found := false
	for _, s := range out.Streams {
		switch {
		case s.Type == "audio" && s.Codec != "" && s.Codec != "unknown":
			// iPhones add a spatial audio track that ffmpeg may not decode; the
			// first track is always the ordinary one.
			info.HasAudio = true
		case s.Type == "video" && s.Disposition.AttachedPic == 0 && !found:
			found = true
			info.Width, info.Height = s.Width, s.Height
			info.FrameRate = parseRate(s.FrameRate)
			info.HDR = s.ColorTransfer == "arib-std-b67" || s.ColorTransfer == "smpte2084"
			for _, d := range s.SideData {
				if int(math.Abs(d.Rotation))%180 == 90 {
					info.Width, info.Height = info.Height, info.Width
				}
			}
			info.Duration = parseSeconds(s.Duration)
		}
	}
	if info.Duration == 0 {
		info.Duration = parseSeconds(out.Format.Duration)
	}
	if !found || info.Width <= 0 || info.Height <= 0 || info.Duration <= 0 {
		return info, domain.Permanent("the file contains no video")
	}
	if max(info.Width, info.Height) > maxInputSide {
		return info, domain.Permanent("the video is too large (%dx%d)", info.Width, info.Height)
	}
	return info, nil
}

func parseSeconds(s string) time.Duration {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 || f > 1e6 {
		return 0
	}
	return time.Duration(f * float64(time.Second))
}

func parseRate(s string) float64 {
	n, d, _ := strings.Cut(s, "/")
	num, err1 := strconv.ParseFloat(n, 64)
	den, err2 := strconv.ParseFloat(d, 64)
	if err1 != nil || err2 != nil || den == 0 {
		return 0
	}
	return num / den
}

// Transcode makes the H.264/AAC MP4 sent to Instagram. It also drops all
// metadata, which on phones includes the GPS position.
func (Tool) Transcode(ctx context.Context, in, out string, info usecase.MediaInfo) error {
	fps := info.FrameRate
	switch {
	case fps < minFrameRate:
		fps = 30
	case fps > maxFrameRate:
		fps = maxFrameRate
	}
	var filters []string
	if info.HDR {
		// Without tone mapping, HDR phone videos come out grey.
		filters = append(filters, "zscale=t=linear:npl=100", "format=gbrpf32le", "zscale=p=bt709",
			"tonemap=hable:desat=0", "zscale=t=bt709:m=bt709:r=tv")
	}
	filters = append(filters, fit(maxOutputSide), fmt.Sprintf("fps=%.3f", fps), "setsar=1", "format=yuv420p")

	// Keep long videos under the size limit.
	bitrate := min(maxVideoBitrate, int(maxFileBits/info.Duration.Seconds())-audioBitrate)

	args := slices.Concat([]string{"-v", "error", "-nostdin", "-y"}, safeInput, []string{"-i", in,
		"-map", "0:V:0", "-map", "0:a:0?", "-map_metadata", "-1", "-map_chapters", "-1",
		"-vf", strings.Join(filters, ","),
		"-c:v", "libx264", "-preset", "medium", "-profile:v", "high", "-crf", "20",
		"-maxrate", strconv.Itoa(bitrate), "-bufsize", strconv.Itoa(2 * bitrate), "-flags", "+cgop",
		"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709",
		"-c:a", "aac", "-b:a", strconv.Itoa(audioBitrate), "-ar", "48000", "-ac", "2",
		// Instagram wants the index first and no edit lists.
		"-movflags", "+faststart", "-use_editlist", "0",
		"-f", "mp4", out})
	_, err := run(ctx, "ffmpeg", args...)
	return err
}

// Preview makes the small version that moderators watch.
func (Tool) Preview(ctx context.Context, in, out string) error {
	args := slices.Concat([]string{"-v", "error", "-nostdin", "-y"}, safeInput, []string{"-i", in,
		"-map", "0:V:0", "-map", "0:a:0?", "-vf", fit(854),
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "26", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", "96k", "-movflags", "+faststart", "-f", "mp4", out})
	_, err := run(ctx, "ffmpeg", args...)
	return err
}

// fit scales down so that the longest side is at most n, with even dimensions.
func fit(n int) string {
	return fmt.Sprintf("scale=w='trunc(iw*min(1,%[1]d/max(iw,ih))/2)*2':h='trunc(ih*min(1,%[1]d/max(iw,ih))/2)*2'", n)
}
