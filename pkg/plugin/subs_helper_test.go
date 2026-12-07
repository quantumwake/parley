package plugin

import "time"

// saveSub records a subscription the way tests set one up: a session's
// half and the machine record (cursor forward only), or the machine record
// alone outside a session. Production code saves through placeSub
// (positioning), saveHandled (a session's handling) or advanceMachine (the
// terminal's); this stands in for all three in fixtures.
func saveSub(env Env, s Subscription) error {
	if env.Session == "" {
		return writeJSONFile(subFile(env, s.Name), s)
	}

	if err := writeJSONFile(sessionFile(env, s.Name), sessionState{Cursor: s.Cursor, Participant: s.Participant, Mode: s.Mode, DigestPick: s.DigestPick, SeenMs: time.Now().UnixMilli(), Joined: true}); err != nil {
		return err
	}

	machine, ok := readMachine(env, s.Name)
	if !ok {
		machine = s
		machine.Participant = ""
	}

	if ok && machine.Cursor >= s.Cursor {
		return nil
	}

	machine.Cursor = max(machine.Cursor, s.Cursor)
	return writeJSONFile(subFile(env, s.Name), machine)
}
