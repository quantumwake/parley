package plugin

// sessionseat.go is about a seat that was made for one agent session. The
// directory ends it when it was not used for some time (InviteAgent, idle):
// its keys are deleted, so the key answers "invalid credentials" from then
// on. A session that comes back later must hear what happened, not that.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/profile"
)

// sessionSeatFile marks a profile whose seat was made for one session. It is
// not a field of profile.json: an older parley refuses a field that it does
// not know.
const sessionSeatFile = "session-seat"

// SeatEnded is what a person or an agent is told when the seat has ended.
const SeatEnded = "the agent of this session has ended. An agent for one session ends when the session does not use it for some time, or when a person removes it. To make a new one, a person runs `parley login` in their own terminal"

// MarkSessionSeat says that the profile's seat is for one session.
func MarkSessionSeat(name string) error {
	return os.WriteFile(filepath.Join(profile.PathsFor(name).Root, sessionSeatFile), []byte("open\n"), 0o600)
}

// SessionSeatEnded says whether err is the end of a seat that was made for
// one session.
func SessionSeatEnded(env Env, err error) bool {
	if err == nil || env.Profile.Paths.Root == "" {
		return false
	}

	msg := err.Error()
	refused := strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "seat_retired")
	return refused && markerSet(filepath.Join(env.Profile.Paths.Root, sessionSeatFile))
}

// seatEndBudget bounds the question at a session's start.
const seatEndBudget = 3 * time.Second

// sessionSeatNotice is SeatEnded when the seat has ended, "" otherwise. It
// asks for a token only in a profile that is marked, and a token that is
// still good is not asked for again.
func sessionSeatNotice(ctx context.Context, env Env) string {
	if env.Profile.Paths.Root == "" || !markerSet(filepath.Join(env.Profile.Paths.Root, sessionSeatFile)) {
		return ""
	}

	ctx, cancel := context.WithTimeout(ctx, seatEndBudget)
	defer cancel()
	if _, err := claimsOf(ctx, env); !SessionSeatEnded(env, err) {
		return ""
	}

	return "parley: " + SeatEnded + ". Nothing is sent or recorded until then. Tell the user."
}
