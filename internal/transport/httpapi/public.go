package httpapi

import (
	"net/http"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// pathID reads a UUID from the path. An ID that is not a UUID cannot exist.
func pathID(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		writeError(c, domain.ErrNotFound)
	}
	return id, err == nil
}

type angleRange struct {
	Min     int `json:"min"`
	Max     int `json:"max"`
	Default int `json:"default"`
}

type board struct {
	ID    string      `json:"id"`
	Name  string      `json:"name"`
	Angle *angleRange `json:"angle"`
}

func (a *API) listBoards(c *gin.Context) {
	boards, err := a.Uploads.ListBoards(c.Request.Context())
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]board, len(boards))
	for i, b := range boards {
		items[i] = board{ID: b.ID, Name: b.Name}
		if b.Angle != nil {
			items[i].Angle = &angleRange{b.Angle.Min, b.Angle.Max, b.Angle.Default}
		}
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

type song struct {
	ID              string  `json:"id"`
	Title           string  `json:"title"`
	Artist          string  `json:"artist"`
	DurationSeconds float64 `json:"duration_seconds"`
	CoverURL        *string `json:"cover_url"`
	PreviewURL      *string `json:"preview_url"`
}

func (a *API) searchSongs(c *gin.Context) {
	songs, err := a.Songs.Search(c.Request.Context(), c.Query("q"), c.ClientIP())
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]song, len(songs))
	for i, s := range songs {
		items[i] = song{ID: s.ID, Title: s.Title, Artist: s.Artist, DurationSeconds: s.Duration.Seconds()}
		if s.CoverURL != "" {
			items[i].CoverURL = &s.CoverURL
		}
		if s.PreviewURL != "" {
			items[i].PreviewURL = &s.PreviewURL
		}
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

type createUploadRequest struct {
	InstagramUsername string `json:"instagram_username"`
	Videos            []struct {
		ContentType string `json:"content_type"`
		SizeBytes   int64  `json:"size_bytes"`
		BoulderName string `json:"boulder_name"`
		Grade       string `json:"grade"`
		BoardID     string `json:"board_id"`
		Angle       *int   `json:"angle"`
	} `json:"videos"`
	SongID         string `json:"song_id"`
	Message        string `json:"message"`
	TurnstileToken string `json:"turnstile_token"`
	Consent        bool   `json:"consent"`
}

type presignedUpload struct {
	URL       string            `json:"url"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expires_at"`
}

type createdVideo struct {
	VideoID uuid.UUID       `json:"video_id"`
	Upload  presignedUpload `json:"upload"`
}

func (a *API) createUpload(c *gin.Context) {
	var req createUploadRequest
	if !decode(c, &req) {
		return
	}
	in := usecase.CreateUpload{
		InstagramUsername: req.InstagramUsername, SongID: req.SongID, Message: req.Message,
		TurnstileToken: req.TurnstileToken, Consent: req.Consent, IP: c.ClientIP(),
	}
	for _, v := range req.Videos {
		in.Videos = append(in.Videos, usecase.NewVideo(v))
	}
	out, err := a.Uploads.Create(c.Request.Context(), in)
	if err != nil {
		writeError(c, err)
		return
	}
	videos := make([]createdVideo, len(out.Videos))
	for i, v := range out.Videos {
		videos[i] = createdVideo{v.ID, presignedUpload{v.Upload.URL, http.MethodPut, v.Upload.Headers, v.Upload.ExpiresAt.UTC()}}
	}
	c.JSON(http.StatusCreated, gin.H{"submission_id": out.SubmissionID, "upload_token": out.Token, "videos": videos})
}

type uploadStatus struct {
	VideoID      uuid.UUID `json:"video_id"`
	Status       string    `json:"status"`
	InstagramURL *string   `json:"instagram_url"`
}

func newUploadStatus(v domain.Video) uploadStatus {
	s := uploadStatus{VideoID: v.ID, Status: v.Status.UploaderStatus()}
	if v.Status == domain.StatusPublished {
		s.InstagramURL = v.Instagram.URL
	}
	return s
}

const uploadTokenHeader = "X-Upload-Token"

func (a *API) getUploadStatus(c *gin.Context) {
	id, ok := pathID(c, "videoId")
	if !ok {
		return
	}
	v, err := a.Uploads.Status(c.Request.Context(), id, c.GetHeader(uploadTokenHeader), c.ClientIP())
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, newUploadStatus(v))
}

func (a *API) completeUpload(c *gin.Context) {
	id, ok := pathID(c, "videoId")
	if !ok {
		return
	}
	v, err := a.Uploads.Complete(c.Request.Context(), id, c.GetHeader(uploadTokenHeader), c.ClientIP())
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, newUploadStatus(v))
}

func (a *API) createTakedown(c *gin.Context) {
	var req struct {
		InstagramURL   string `json:"instagram_url"`
		Reason         string `json:"reason"`
		Details        string `json:"details"`
		ContactEmail   string `json:"contact_email"`
		TurnstileToken string `json:"turnstile_token"`
	}
	if !decode(c, &req) {
		return
	}
	err := a.Takedowns.Create(c.Request.Context(), usecase.NewTakedown{
		InstagramURL: req.InstagramURL, Reason: req.Reason, Details: req.Details,
		ContactEmail: req.ContactEmail, TurnstileToken: req.TurnstileToken, IP: c.ClientIP(),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	// Says nothing about whether the link matched a video.
	c.Status(http.StatusAccepted)
}
