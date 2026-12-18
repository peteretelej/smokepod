//go:build unix && !linux && !darwin

package smokepod

import (
	"errors"
	"os"
)

// Check and Draft reject unsupported hosts before staging the executable.
func leaderExited(int) (bool, error) { return false, errors.ErrUnsupported }

func publishDraft(*os.File, string, string) error { return errors.ErrUnsupported }
