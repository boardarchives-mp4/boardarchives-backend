package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"

	"boardarchives-backend/internal/domain"

	"github.com/gin-gonic/gin"
)

type fieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// problem is an error in RFC 9457 format.
type problem struct {
	Type   string       `json:"type"`
	Title  string       `json:"title"`
	Status int          `json:"status"`
	Detail string       `json:"detail,omitempty"`
	Errors []fieldError `json:"errors,omitempty"`
}

func (p problem) write(c *gin.Context) {
	body, _ := json.Marshal(p)
	c.Abort()
	c.Data(p.Status, "application/problem+json", body)
}

var problems = []struct {
	err error
	p   problem
}{
	{domain.ErrNotFound, problem{Type: "/problems/not-found", Title: "Not found", Status: http.StatusNotFound}},
	{domain.ErrUnauthorized, problem{Type: "/problems/unauthorized", Title: "Credentials are missing or invalid", Status: http.StatusUnauthorized}},
	{domain.ErrBadCredentials, problem{Type: "/problems/bad-credentials", Title: "Wrong email or password", Status: http.StatusUnauthorized}},
	{domain.ErrCaptchaFailed, problem{Type: "/problems/captcha-failed", Title: "The anti-robot check failed, please try again", Status: http.StatusForbidden}},
	{domain.ErrFileTooLarge, problem{Type: "/problems/file-too-large", Title: "A video is over the 300 MB limit", Status: http.StatusRequestEntityTooLarge}},
	{domain.ErrFileMissing, problem{Type: "/problems/file-missing", Title: "The uploaded file was not found", Status: http.StatusConflict}},
	{domain.ErrFileSizeDiffers, problem{Type: "/problems/file-size-mismatch", Title: "The uploaded file does not have the declared size", Status: http.StatusConflict}},
	{domain.ErrUploadExpired, problem{Type: "/problems/upload-expired", Title: "The upload has expired, please submit the video again", Status: http.StatusConflict}},
	{domain.ErrFilesDeleted, problem{Type: "/problems/files-deleted", Title: "The stored files were already deleted", Status: http.StatusConflict}},
	{domain.ErrStorageFull, problem{Type: "/problems/storage-full", Title: "We can't accept more videos at the moment, please try again in a few days", Status: http.StatusInsufficientStorage}},
	{domain.ErrSongsUnavailable, problem{Type: "/problems/songs-unavailable", Title: "Songs are not available", Status: http.StatusServiceUnavailable}},
	{domain.ErrSubmissionNotReady, problem{Type: "/problems/submission-not-ready", Title: "Videos of this submission are still being uploaded or processed", Status: http.StatusConflict}},
	{domain.ErrInvalidState, problem{Type: "/problems/invalid-state", Title: "Not allowed in the current status", Status: http.StatusConflict}},
}

func writeError(c *gin.Context, err error) {
	var validation *domain.ValidationError
	if errors.As(err, &validation) {
		p := problem{Type: "/problems/validation", Title: "The request is invalid", Status: http.StatusBadRequest}
		for _, f := range validation.Fields {
			p.Errors = append(p.Errors, fieldError(f))
		}
		// The frontend shows the detail, so name the first field there too.
		p.Detail = p.Errors[0].Field + " " + p.Errors[0].Message
		p.write(c)
		return
	}
	var limited *domain.RateLimitError
	if errors.As(err, &limited) {
		c.Header("Retry-After", strconv.Itoa(max(1, int(math.Ceil(limited.RetryAfter.Seconds())))))
		problem{Type: "/problems/rate-limited", Title: "Too many requests", Status: http.StatusTooManyRequests}.write(c)
		return
	}
	for _, known := range problems {
		if errors.Is(err, known.err) {
			known.p.write(c)
			return
		}
	}
	if c.Request.Context().Err() == nil { // otherwise the client left
		slog.Error("request failed", "method", c.Request.Method, "route", c.FullPath(), "error", err)
	}
	internalError.write(c)
}

var internalError = problem{Type: "/problems/internal", Title: "Unexpected error", Status: http.StatusInternalServerError}

func badRequest(field, message string) error {
	return &domain.ValidationError{Fields: []domain.FieldError{{Field: field, Message: message}}}
}

const maxBody = 1 << 20

// encoding/json writes videos.0.angle where validation writes videos[0].angle.
var arrayIndex = regexp.MustCompile(`\.(\d+)`)

// decode reads the JSON body into out, or writes the error and returns false.
func decode(c *gin.Context, out any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
	err := dec.Decode(out)
	if err == nil && dec.Decode(&struct{}{}) != io.EOF {
		err = errors.New("more than one JSON value")
	}
	if err == nil {
		return true
	}
	var tooLarge *http.MaxBytesError
	var wrongType *json.UnmarshalTypeError
	switch {
	case errors.As(err, &tooLarge):
		problem{Type: "/problems/body-too-large", Title: "The request body is too large", Status: http.StatusRequestEntityTooLarge}.write(c)
	case errors.As(err, &wrongType) && wrongType.Field != "":
		writeError(c, badRequest(arrayIndex.ReplaceAllString(wrongType.Field, "[$1]"), "has the wrong type"))
	default:
		writeError(c, badRequest("body", "must be a valid JSON object"))
	}
	return false
}
