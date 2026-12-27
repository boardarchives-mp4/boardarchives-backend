package domain

import (
	"time"

	"github.com/google/uuid"
)

type Moderator struct {
	ID           uuid.UUID
	Email        string
	DisplayName  string
	PasswordHash string
	DisabledAt   *time.Time
}
