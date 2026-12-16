package plugin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/quantumwake/statefs/pkg/identityfile"
)

// seatEnv is a seat of the machine: its own identity, the same data
// directory, directory and organization as the others.
func seatEnv(t *testing.T, base Env, name string) Env {
	t.Helper()
	dir := t.TempDir()
	f, _ := identityfile.Generate(name)
	if err := identityfile.Write(filepath.Join(dir, "identity"), f); err != nil {
		t.Fatal(err)
	}

	env := base
	env.IdentityPath = filepath.Join(dir, "identity")
	return env
}

func pinsIn(t *testing.T, env Env) gatewayPins {
	t.Helper()
	var f gatewayPins
	b, err := os.ReadFile(gatewayPinPath(env))
	if err != nil {
		t.Fatal(err)
	}

	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}

	return f
}

// A4: two seats in one data folder, with a tenant named: one pin, and both
// seats use it.
func TestTwoSeatsShareOnePinForATenant(t *testing.T) {
	fixedClock(t)
	ctx := context.Background()
	base := pinEnv(t)
	base.Tenant = testSlug
	alice, bob := seatEnv(t, base, "alice"), seatEnv(t, base, "bob")
	for _, e := range []Env{alice, bob} {
		if _, _, err := PinGateway(ctx, e, dirOf(svc(testGW))); err != nil {
			t.Fatal(err)
		}
	}

	if n := len(pinsIn(t, base).Pins); n != 1 {
		t.Fatalf("%d pins for one directory and organization, want 1", n)
	}

	for name, e := range map[string]Env{"alice": alice, "bob": bob, "no seat": base} {
		if slug, gw := pinnedGateway(e); gw.Name != testGW || slug != testSlug {
			t.Errorf("%s: %q %+v", name, slug, gw)
		}
	}

	// Without a tenant named, each seat still finds the pin it made.
	noTenant := func(e Env) Env { e.Tenant = ""; return e }
	for name, e := range map[string]Env{"alice": alice, "bob": bob} {
		if _, gw := pinnedGateway(noTenant(e)); gw.Name != testGW {
			t.Errorf("%s with no tenant: %+v", name, gw)
		}
	}

	// A third seat that never pinned has none.
	if _, gw := pinnedGateway(noTenant(seatEnv(t, base, "carol"))); gw.Name != "" {
		t.Errorf("a seat that never pinned uses a pin: %+v", gw)
	}
}

// A4: a file from before (one entry for each seat) with the same member is
// one pin. Entries that disagree fail closed, say what to do, and a person
// clears them.
func TestPinsOfTwoSeatsThatAgreeOrNot(t *testing.T) {
	fixedClock(t)
	ctx := context.Background()
	base := pinEnv(t)
	base.Tenant = testSlug
	write := func(pins ...gatewayPin) {
		b, _ := json.Marshal(gatewayPins{Pins: pins})
		_ = os.WriteFile(gatewayPinPath(base), b, 0o600)
	}
	pin := func(seat, name, id string) gatewayPin {
		return gatewayPin{Directory: base.Directory, Tenant: testSlug, Seat: seat, Name: name, MemberID: id, PinnedMs: 1}
	}

	write(pin("a", testGW, "m1"), pin("b", testGW, "m1"), pin("c", testGW, ""))
	if _, gw := pinnedGateway(base); gw.Name != testGW || gw.Changed {
		t.Fatalf("pins that agree: %+v", gw)
	}

	for name, pins := range map[string][]gatewayPin{
		"another name":      {pin("a", testGW, "m1"), pin("b", testGW2, "m2")},
		"another member id": {pin("a", testGW, "m1"), pin("b", testGW, "m2")},
	} {
		write(pins...)
		before, _ := os.ReadFile(gatewayPinPath(base))
		_, gw := pinnedGateway(base)
		if gw.Name != "" || !gw.Changed {
			t.Errorf("%s: pins that disagree are used: %+v", name, gw)
		}

		if s := GatewayStatus(base); !strings.Contains(s, "parley gateway confirm") {
			t.Errorf("%s: the status does not say what to do: %s", name, s)
		}

		if res, _, err := PinGateway(ctx, base, dirOf(svc(testGW))); err != nil || res != PinTrouble {
			t.Errorf("%s: PinGateway %v %v", name, res, err)
		}

		if after, _ := os.ReadFile(gatewayPinPath(base)); string(after) != string(before) {
			t.Errorf("%s: PinGateway wrote over pins that disagree", name)
		}

		old := agentHost
		agentHost = func() string { return "claude-code" }
		_, err := ConfirmGateway(base)
		agentHost = old
		if err == nil {
			t.Errorf("%s: an agent cleared the pins", name)
		}

		if _, err := ConfirmGateway(base); err != nil {
			t.Errorf("%s: a person could not clear them: %v", name, err)
		}

		if res, _, err := PinGateway(ctx, base, dirOf(svc(testGW))); err != nil || res != PinSet {
			t.Errorf("%s: after the clearing: %v %v", name, res, err)
		}

		if _, gw := pinnedGateway(base); gw.Name != testGW || gw.Changed {
			t.Errorf("%s: after the clearing: %+v", name, gw)
		}
	}
}

// A6: a pin file that exists and cannot be read is not "no pin".
func TestAnUnreadablePinFileIsNotNoPin(t *testing.T) {
	fixedClock(t)
	ctx := context.Background()
	for name, content := range map[string]string{"empty": "", "cut": `{"pins":[{"directory":"https://dir`, "text": "hello", "a list": "[]", "null": "null", "an object": "{}", "no pins": `{"pins":[]}`, "pins null": `{"pins":null}`} {
		env := pinEnv(t)
		if _, _, err := PinGateway(ctx, env, dirOf(svc(testGW))); err != nil {
			t.Fatal(err)
		}

		// A change waits for a person...
		_, _, _ = PinGateway(ctx, env, dirOf(svc(testGW2)))
		// ...and the file breaks.
		if err := os.WriteFile(gatewayPinPath(env), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}

		_, gw := pinnedGateway(env)
		if gw.Name != "" || !gw.Changed {
			t.Errorf("%s: %+v", name, gw)
		}

		v := JudgeSlackPost(slackRow(nil), testSlug, gw, testNow)
		if m := v.Mark(); !strings.Contains(m, "parley gateway confirm") || !strings.Contains(m, "[Slack writer not checked]") {
			t.Errorf("%s: the mark is %q", name, m)
		}

		if res, _, _ := PinGateway(ctx, env, dirOf(svc(testGW2))); res == PinSet || res == PinKept {
			t.Errorf("%s: the next join pinned the new member: %v", name, res)
		}

		if b, _ := os.ReadFile(gatewayPinPath(env)); string(b) != content {
			t.Errorf("%s: the broken file was written over", name)
		}

		if s := GatewayStatus(env); !strings.Contains(s, "parley gateway confirm") {
			t.Errorf("%s: %s", name, s)
		}

		if _, err := ConfirmGateway(env); err != nil {
			t.Errorf("%s: confirm: %v", name, err)
		}

		if res, _, _ := PinGateway(ctx, env, dirOf(svc(testGW2))); res != PinSet {
			t.Errorf("%s: after the confirm: %v", name, res)
		}
	}

	// A file with a pin and no pending change that is missing is no pin.
	env := pinEnv(t)
	if _, gw := pinnedGateway(env); gw.Changed {
		t.Fatalf("no file is not a broken file: %+v", gw)
	}

	// A file that exists and that the process cannot read.
	if os.Getuid() != 0 {
		_, _, _ = PinGateway(ctx, env, dirOf(svc(testGW)))
		_ = os.Chmod(gatewayPinPath(env), 0)
		defer os.Chmod(gatewayPinPath(env), 0o600)
		if _, gw := pinnedGateway(env); gw.Name != "" || !gw.Changed {
			t.Errorf("a file that cannot be read: %+v", gw)
		}
	}
}

// A5: a key file that is short or empty is made again, in one step.
func TestAShortMarkKeyIsRepairedAtOnce(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "short": "abc", "31 bytes": strings.Repeat("a", 31)} {
		env := pinEnv(t)
		path := filepath.Join(env.DataDir, "slack-mark.key")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		keys := make([][]byte, 8)
		for i := range keys {
			wg.Add(1)
			go func() {
				defer wg.Done()
				keys[i] = newMarkAuth(env).key
			}()
		}

		wg.Wait()
		b, err := os.ReadFile(path)
		if err != nil || len(b) < 32 {
			t.Fatalf("%s: the key file is %d bytes (%v)", name, len(b), err)
		}

		if _, err := hex.DecodeString(string(b)); err != nil {
			t.Errorf("%s: the key is not hex: %v", name, err)
		}

		for i, k := range keys {
			if string(k) != string(b) {
				t.Errorf("%s: process %d has another key than the file", name, i)
			}
		}

		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v", name, st.Mode().Perm())
		}

		if string(newMarkAuth(env).key) != string(b) {
			t.Errorf("%s: a second read has another key", name)
		}
	}
}
