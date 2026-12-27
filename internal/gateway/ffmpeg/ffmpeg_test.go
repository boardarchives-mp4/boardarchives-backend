package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"boardarchives-backend/internal/domain"
)

func needFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
}

func makeVideo(t *testing.T, name string, args ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	out, err := exec.Command("ffmpeg", append(append([]string{"-v", "error", "-y"}, args...), path)...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return path
}

func TestTranscode(t *testing.T) {
	needFFmpeg(t)
	tone := []string{"-f", "lavfi", "-i", "sine=duration=4", "-shortest"}
	src := func(size, rate string) []string {
		return []string{"-f", "lavfi", "-i", "testsrc2=duration=4:size=" + size + ":rate=" + rate}
	}
	for name, tc := range map[string]struct {
		file  string
		w, h  int
		fps   float64
		audio bool
		hdr   bool
	}{
		"plain":     {file: makeVideo(t, "a.mp4", append(append(src("640x360", "30"), tone...), "-metadata", "location=+48.8+002.3/", "-c:v", "libx264", "-c:a", "aac")...), w: 640, h: 360, fps: 30, audio: true},
		"odd, slow": {file: makeVideo(t, "b.mov", append(src("321x243", "10"), "-c:v", "mpeg4")...), w: 320, h: 242, fps: 30},
		"4K 120fps": {file: makeVideo(t, "c.mp4", "-f", "lavfi", "-i", "testsrc2=duration=3.5:size=2160x3840:rate=120", "-c:v", "libx264", "-preset", "ultrafast"), w: 1080, h: 1920, fps: 60},
		"HDR": {file: makeVideo(t, "d.mov", append(src("640x360", "30"), "-vf", "format=yuv420p10le", "-c:v", "libx265", "-x265-params", "log-level=none:colorprim=bt2020:transfer=arib-std-b67:colormatrix=bt2020nc",
			"-color_primaries", "bt2020", "-color_trc", "arib-std-b67", "-colorspace", "bt2020nc", "-color_range", "tv")...), w: 640, h: 360, fps: 30, hdr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			in, err := Tool{}.Probe(ctx, tc.file)
			if err != nil {
				t.Fatal(err)
			}
			if in.HDR != tc.hdr || in.HasAudio != tc.audio {
				t.Errorf("input: %+v", in)
			}
			out := filepath.Join(t.TempDir(), "out.mp4")
			if err := (Tool{}).Transcode(ctx, tc.file, out, in); err != nil {
				t.Fatal(err)
			}
			got, err := Tool{}.Probe(ctx, out)
			if err != nil {
				t.Fatal(err)
			}
			if got.Width != tc.w || got.Height != tc.h || got.FrameRate < tc.fps-0.1 || got.FrameRate > tc.fps+0.1 ||
				got.HasAudio != tc.audio || got.HDR || got.Duration < 3400*time.Millisecond || got.Duration > 4200*time.Millisecond {
				t.Errorf("output: %+v", got)
			}
			raw, _ := os.ReadFile(out)
			if bytes.Index(raw, []byte("moov")) > bytes.Index(raw, []byte("mdat")) {
				t.Error("moov is not at the front")
			}
			for _, bad := range []string{"elst", "+48.8"} {
				if bytes.Contains(raw, []byte(bad)) {
					t.Errorf("output contains %q", bad)
				}
			}
			codecs, _ := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,pix_fmt", "-of", "csv=p=0", out).Output()
			if !strings.Contains(string(codecs), "h264,yuv420p") || tc.audio && !strings.Contains(string(codecs), "aac") {
				t.Errorf("codecs: %s", codecs)
			}
			preview := filepath.Join(t.TempDir(), "preview.mp4")
			if err := (Tool{}).Preview(ctx, out, preview); err != nil {
				t.Fatal(err)
			}
			if p, err := (Tool{}).Probe(ctx, preview); err != nil || max(p.Width, p.Height) > 854 {
				t.Errorf("preview: %+v %v", p, err)
			}
		})
	}
}

func TestRotationSwapsDimensions(t *testing.T) {
	needFFmpeg(t)
	flat := makeVideo(t, "flat.mp4", "-f", "lavfi", "-i", "testsrc2=duration=3:size=640x360:rate=30", "-c:v", "libx264")
	turned := makeVideo(t, "turned.mp4", "-display_rotation", "90", "-i", flat, "-c", "copy")
	info, err := Tool{}.Probe(context.Background(), turned)
	if err != nil || info.Width != 360 || info.Height != 640 {
		t.Fatalf("%+v %v", info, err)
	}
	out := filepath.Join(t.TempDir(), "o.mp4")
	if err := (Tool{}).Transcode(context.Background(), turned, out, info); err != nil {
		t.Fatal(err)
	}
	if info, _ = (Tool{}).Probe(context.Background(), out); info.Width != 360 || info.Height != 640 {
		t.Errorf("%+v", info)
	}
}

func TestProbeRefusesOtherFiles(t *testing.T) {
	needFFmpeg(t)
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(content), 0o600)
		return p
	}
	for name, path := range map[string]string{
		"text":     write("a.mp4", "not a video"),
		"empty":    write("b.mp4", ""),
		"playlist": write("c.mp4", "#EXTM3U\n#EXTINF:10,\nfile:///etc/passwd\n#EXT-X-ENDLIST\n"),
		"audio":    makeVideo(t, "d.mp4", "-f", "lavfi", "-i", "sine=duration=4", "-c:a", "aac"),
		"webm":     makeVideo(t, "e.mkv", "-f", "lavfi", "-i", "testsrc2=duration=3:size=64x64", "-c:v", "libx264"),
	} {
		_, err := Tool{}.Probe(context.Background(), path)
		var p *domain.PermanentError
		if !errors.As(err, &p) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var p *domain.PermanentError
	if _, err := (Tool{}).Probe(ctx, "x"); errors.As(err, &p) || err == nil {
		t.Errorf("an interrupted probe must be retried: %v", err)
	}
}
