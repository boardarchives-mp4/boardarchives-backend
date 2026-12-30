package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type moderator struct {
	ID          uuid.UUID `json:"id"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
}

func (a *API) login(c *gin.Context) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decode(c, &req) {
		return
	}
	m, token, err := a.Auth.Login(c.Request.Context(), req.Email, req.Password, c.ClientIP())
	if err != nil {
		writeError(c, err)
		return
	}
	a.setCookie(c, token, int(a.Auth.SessionTTL.Seconds()))
	c.JSON(http.StatusOK, moderator{m.ID, m.Email, m.DisplayName})
}

func (a *API) logout(c *gin.Context) {
	token, _ := c.Cookie(cookieName)
	if err := a.Auth.Logout(c.Request.Context(), token); err != nil {
		writeError(c, err)
		return
	}
	a.setCookie(c, "", -1)
	c.Status(http.StatusNoContent)
}

func (a *API) me(c *gin.Context) {
	m := currentModerator(c)
	c.JSON(http.StatusOK, moderator{m.ID, m.Email, m.DisplayName})
}

type boardRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type songRef struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Artist string `json:"artist"`
}

type video struct {
	ID                uuid.UUID          `json:"id"`
	SubmissionID      uuid.UUID          `json:"submission_id"`
	Status            domain.VideoStatus `json:"status"`
	InstagramUsername *string            `json:"instagram_username"`
	BoulderName       string             `json:"boulder_name"`
	Grade             *string            `json:"grade"`
	Board             boardRef           `json:"board"`
	Angle             *int               `json:"angle"`
	Song              *songRef           `json:"song"`
	Message           *string            `json:"message"`
	SizeBytes         int64              `json:"size_bytes"`
	DurationSeconds   *float64           `json:"duration_seconds"`
	Width             *int               `json:"width"`
	Height            *int               `json:"height"`
	CreatedAt         time.Time          `json:"created_at"`
	UpdatedAt         time.Time          `json:"updated_at"`
}

func newVideo(v domain.Video) video {
	out := video{
		ID: v.ID, SubmissionID: v.SubmissionID, Status: v.Status, InstagramUsername: v.InstagramUsername,
		BoulderName: v.BoulderName, Grade: v.Grade, Board: boardRef(v.Board), Angle: v.Angle, Message: v.Message,
		SizeBytes: v.SizeBytes, DurationSeconds: v.DurationSeconds, Width: v.Width, Height: v.Height,
		CreatedAt: v.CreatedAt.UTC(), UpdatedAt: v.UpdatedAt.UTC(),
	}
	if v.Song != nil {
		out.Song = &songRef{v.Song.ID, v.Song.Title, v.Song.Artist}
	}
	return out
}

type videoDetail struct {
	video
	PreviewURL      *string    `json:"preview_url"`
	Caption         *string    `json:"caption"`
	InstagramURL    *string    `json:"instagram_url"`
	ReviewedBy      *uuid.UUID `json:"reviewed_by"`
	ReviewedAt      *time.Time `json:"reviewed_at"`
	RejectionReason *string    `json:"rejection_reason"`
	RejectionNote   *string    `json:"rejection_note"`
	LastError       *string    `json:"last_error"`
}

func newVideoDetail(v domain.Video, preview string) videoDetail {
	d := videoDetail{
		video: newVideo(v), Caption: v.Caption, InstagramURL: v.Instagram.URL, ReviewedBy: v.ReviewedBy,
		ReviewedAt: v.ReviewedAt, RejectionReason: v.RejectionReason, RejectionNote: v.RejectionNote, LastError: v.LastError,
	}
	if preview != "" {
		d.PreviewURL = &preview
	}
	return d
}

// pageParams reads cursor and limit, or writes the error and returns false.
func pageParams(c *gin.Context) (after *usecase.Cursor, limit int, ok bool) {
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "20"))
	if err != nil || limit < 1 || limit > 100 {
		writeError(c, badRequest("limit", "must be between 1 and 100"))
		return nil, 0, false
	}
	if raw := c.Query("cursor"); raw != "" {
		if after = decodeCursor(raw); after == nil {
			writeError(c, badRequest("cursor", "is invalid"))
			return nil, 0, false
		}
	}
	return after, limit, true
}

func encodeCursor(c *usecase.Cursor) *string {
	if c == nil {
		return nil
	}
	s := base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.CreatedAt.UnixMicro(), 10) + "." + c.ID.String()))
	return &s
}

func decodeCursor(s string) *usecase.Cursor {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil
	}
	at, id, _ := strings.Cut(string(raw), ".")
	micros, err1 := strconv.ParseInt(at, 10, 64)
	uid, err2 := uuid.Parse(id)
	// The bounds keep the time within what PostgreSQL can represent.
	if err1 != nil || err2 != nil || micros < 0 || micros > 253402300799e6 {
		return nil
	}
	return &usecase.Cursor{CreatedAt: time.UnixMicro(micros), ID: uid}
}

func (a *API) listVideos(c *gin.Context) {
	after, limit, ok := pageParams(c)
	if !ok {
		return
	}
	status := domain.VideoStatus(c.DefaultQuery("status", string(domain.StatusPendingReview)))
	if !status.Valid() {
		writeError(c, badRequest("status", "is not a known status"))
		return
	}
	videos, next, err := a.Moderation.List(c.Request.Context(), status, after, limit)
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]video, len(videos))
	for i, v := range videos {
		items[i] = newVideo(v)
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "next_cursor": encodeCursor(next)})
}

func (a *API) getVideo(c *gin.Context) {
	id, ok := pathID(c, "videoId")
	if !ok {
		return
	}
	v, preview, err := a.Moderation.Get(c.Request.Context(), id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, newVideoDetail(v, preview))
}

func writeSubmission(c *gin.Context, status int, id uuid.UUID, videos []usecase.ReviewedVideo, err error) {
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]videoDetail, len(videos))
	for i, v := range videos {
		items[i] = newVideoDetail(v.Video, v.PreviewURL)
	}
	c.JSON(status, gin.H{"id": id, "videos": items})
}

func (a *API) getSubmission(c *gin.Context) {
	id, ok := pathID(c, "submissionId")
	if !ok {
		return
	}
	videos, err := a.Moderation.GetSubmission(c.Request.Context(), id)
	writeSubmission(c, http.StatusOK, id, videos, err)
}

// optionalString tells an absent field from null.
type optionalString struct {
	Present bool
	Value   string
}

func (o *optionalString) UnmarshalJSON(b []byte) error {
	o.Present = true
	return json.Unmarshal(b, &o.Value) // leaves "" for null
}

func (a *API) approveSubmission(c *gin.Context) {
	var req struct {
		VideoIDs []string       `json:"video_ids"`
		Caption  *string        `json:"caption"`
		SongID   optionalString `json:"song_id"`
	}
	id, ok := pathID(c, "submissionId")
	if !ok || !decode(c, &req) {
		return
	}
	in := usecase.Approval{Caption: req.Caption, KeepSong: !req.SongID.Present, SongID: req.SongID.Value}
	for i, raw := range req.VideoIDs {
		videoID, err := uuid.Parse(raw)
		if err != nil {
			writeError(c, badRequest(fmt.Sprintf("video_ids[%d]", i), "must be a UUID"))
			return
		}
		in.VideoIDs = append(in.VideoIDs, videoID)
	}
	videos, err := a.Moderation.Approve(c.Request.Context(), id, currentModerator(c).ID, in)
	writeSubmission(c, http.StatusAccepted, id, videos, err)
}

// writeVideo ends the actions on a video, which all answer with it.
func writeVideo(c *gin.Context, status int, v domain.Video, err error) {
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(status, newVideo(v))
}

func (a *API) rejectVideo(c *gin.Context) {
	var req struct {
		Reason string `json:"reason"`
		Note   string `json:"note"`
	}
	id, ok := pathID(c, "videoId")
	if !ok || !decode(c, &req) {
		return
	}
	v, err := a.Moderation.Reject(c.Request.Context(), id, currentModerator(c).ID, req.Reason, req.Note)
	writeVideo(c, http.StatusOK, v, err)
}

func (a *API) retryVideo(c *gin.Context) {
	id, ok := pathID(c, "videoId")
	if !ok {
		return
	}
	v, err := a.Moderation.Retry(c.Request.Context(), id)
	writeVideo(c, http.StatusAccepted, v, err)
}

type takedown struct {
	ID           uuid.UUID             `json:"id"`
	Status       domain.TakedownStatus `json:"status"`
	VideoID      *uuid.UUID            `json:"video_id"`
	InstagramURL string                `json:"instagram_url"`
	Reason       string                `json:"reason"`
	Details      *string               `json:"details"`
	ContactEmail *string               `json:"contact_email"`
	CreatedAt    time.Time             `json:"created_at"`
	ResolvedAt   *time.Time            `json:"resolved_at"`
}

func newTakedown(t domain.Takedown) takedown {
	return takedown{t.ID, t.Status, t.VideoID, t.InstagramURL, t.Reason, t.Details, t.ContactEmail, t.CreatedAt.UTC(), t.ResolvedAt}
}

func (a *API) listTakedowns(c *gin.Context) {
	after, limit, ok := pageParams(c)
	if !ok {
		return
	}
	status := domain.TakedownStatus(c.DefaultQuery("status", string(domain.TakedownOpen)))
	if !status.Valid() {
		writeError(c, badRequest("status", "is not a known status"))
		return
	}
	list, next, err := a.Takedowns.List(c.Request.Context(), status, after, limit)
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]takedown, len(list))
	for i, t := range list {
		items[i] = newTakedown(t)
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "next_cursor": encodeCursor(next)})
}

func (a *API) resolveTakedown(c *gin.Context) {
	var req struct {
		Decision string `json:"decision"`
		Note     string `json:"note"`
	}
	id, ok := pathID(c, "takedownId")
	if !ok || !decode(c, &req) {
		return
	}
	t, err := a.Takedowns.Resolve(c.Request.Context(), id, currentModerator(c).ID, req.Decision, req.Note)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, newTakedown(t))
}
