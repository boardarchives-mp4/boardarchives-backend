package domain

import "fmt"

type AngleRange struct{ Min, Max, Default int }

type Board struct {
	ID    string
	Name  string
	Angle *AngleRange // nil for boards that carry no angle
}

// CheckAngle returns why the angle is not acceptable for the board, or "".
func (b Board) CheckAngle(angle *int) string {
	switch {
	case b.Angle == nil && angle != nil:
		return "must be null for this board"
	case b.Angle != nil && angle == nil:
		return "is required for this board"
	case b.Angle != nil && (*angle < b.Angle.Min || *angle > b.Angle.Max):
		return fmt.Sprintf("must be between %d and %d", b.Angle.Min, b.Angle.Max)
	}
	return ""
}
