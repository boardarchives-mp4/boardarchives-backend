// Package httpapi exposes the use cases over HTTP, as described in openapi.yaml.
package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"

	"github.com/gin-gonic/gin"
)

type API struct {
	Uploads    *usecase.Uploads
	Songs      *usecase.Songs
	Moderation *usecase.Moderation
	Takedowns  *usecase.Takedowns
	Auth       *usecase.Auth
	Ping       func(context.Context) error

	AllowedOrigins []string // origins of the frontend
	TrustedProxies []string // whose X-Forwarded-For is believed
	SecureCookie   bool
}

func (a *API) Router() (http.Handler, error) {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.HandleMethodNotAllowed = true
	if err := r.SetTrustedProxies(a.TrustedProxies); err != nil {
		return nil, err
	}
	r.Use(logRequests, recoverPanics, a.cors, func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("X-Content-Type-Options", "nosniff")
	})
	r.NoRoute(func(c *gin.Context) { writeError(c, domain.ErrNotFound) })
	r.NoMethod(func(c *gin.Context) {
		problem{Type: "/problems/method-not-allowed", Title: "Method not allowed", Status: http.StatusMethodNotAllowed}.write(c)
	})
	r.GET("/healthz", func(c *gin.Context) {
		if err := a.Ping(c.Request.Context()); err != nil {
			writeError(c, err)
			return
		}
		c.String(http.StatusOK, "ok")
	})

	v1 := r.Group("/v1")
	v1.GET("/boards", a.listBoards)
	v1.GET("/songs", a.searchSongs)
	v1.POST("/uploads", a.createUpload)
	v1.GET("/uploads/:videoId", a.getUploadStatus)
	v1.POST("/uploads/:videoId/complete", a.completeUpload)
	v1.POST("/takedown-requests", a.createTakedown)

	v1.POST("/auth/login", a.checkOrigin, a.login)
	session := v1.Group("", a.checkOrigin, a.requireSession)
	session.POST("/auth/logout", a.logout)
	session.GET("/auth/me", a.me)

	mod := session.Group("/moderation")
	mod.GET("/videos", a.listVideos)
	mod.GET("/videos/:videoId", a.getVideo)
	mod.GET("/submissions/:submissionId", a.getSubmission)
	mod.POST("/submissions/:submissionId/approve", a.approveSubmission)
	mod.POST("/videos/:videoId/reject", a.rejectVideo)
	mod.POST("/videos/:videoId/retry", a.retryVideo)
	mod.GET("/takedown-requests", a.listTakedowns)
	mod.POST("/takedown-requests/:takedownId/resolve", a.resolveTakedown)
	return r, nil
}

// logRequests logs the route rather than the URL, and no IP address: neither
// belongs in logs that outlive the retention periods.
func logRequests(c *gin.Context) {
	start := time.Now()
	c.Next()
	route := c.FullPath()
	if route == "/healthz" {
		return
	}
	slog.Info("request", "method", c.Request.Method, "route", route, "status", c.Writer.Status(),
		"duration", time.Since(start).Round(time.Microsecond))
}

func recoverPanics(c *gin.Context) {
	defer func() {
		if r := recover(); r != nil {
			if r == http.ErrAbortHandler {
				panic(r)
			}
			slog.Error("request panicked", "panic", r, "stack", string(debug.Stack()))
			internalError.write(c)
		}
	}()
	c.Next()
}

// cors lets the frontend call the API from another subdomain. It has no effect
// when both are served from the same origin.
func (a *API) cors(c *gin.Context) {
	origin := c.GetHeader("Origin")
	c.Header("Vary", "Origin")
	if origin == "" || !slices.Contains(a.AllowedOrigins, origin) {
		return
	}
	c.Header("Access-Control-Allow-Origin", origin)
	c.Header("Access-Control-Allow-Credentials", "true")
	c.Header("Access-Control-Expose-Headers", "Retry-After")
	if c.Request.Method == http.MethodOptions && c.GetHeader("Access-Control-Request-Method") != "" {
		c.Header("Access-Control-Allow-Methods", "GET, POST")
		c.Header("Access-Control-Allow-Headers", "Content-Type, X-Upload-Token")
		c.Header("Access-Control-Max-Age", "600")
		c.AbortWithStatus(http.StatusNoContent)
	}
}

// checkOrigin protects the cookie-authenticated POST requests from cross-site
// calls. Browsers always send Origin on POST.
func (a *API) checkOrigin(c *gin.Context) {
	if c.Request.Method == http.MethodPost && !slices.Contains(a.AllowedOrigins, c.GetHeader("Origin")) {
		problem{Type: "/problems/origin-not-allowed", Title: "Requests from this origin are not allowed", Status: http.StatusForbidden}.write(c)
	}
}

const (
	cookieName   = "session"
	moderatorKey = "moderator"
)

func (a *API) requireSession(c *gin.Context) {
	token, _ := c.Cookie(cookieName)
	m, err := a.Auth.Authenticate(c.Request.Context(), token)
	if err != nil {
		writeError(c, err)
		return
	}
	c.Set(moderatorKey, m)
}

func currentModerator(c *gin.Context) domain.Moderator {
	return c.MustGet(moderatorKey).(domain.Moderator)
}

func (a *API) setCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: cookieName, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.SecureCookie, SameSite: http.SameSiteStrictMode,
	})
}
