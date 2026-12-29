package bg

import (
	"errors"
	"os"
)

func lockFile(string) (*os.File, error) {
	return nil, errors.New("bg: background agents do not run on Windows yet")
}
