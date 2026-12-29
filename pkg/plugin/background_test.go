package plugin

import (
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
)

func TestWhoMayGiveWork(t *testing.T) {
	pin, none := pinned(t).env, pinEnv(t)
	right := func(r string) func(*event.Event) {
		return func(e *event.Event) { withSlack(e, `{"member":"dana","right":"`+r+`"}`) }
	}
	plain := func(by, act string) event.Event {
		return event.Event{Kind: event.KindPostComment, By: by, Act: act, Content: []byte(`{"text":"hi"}`)}
	}
	kind := func(e event.Event, k event.Kind) event.Event { e.Kind = k; return e }
	for _, c := range []struct {
		name string
		env  Env
		row  event.Event
		may  bool
	}{
		{"may instruct", pin, slackRow(nil), true},
		{"may instruct, by its kind", pin, slackRow(func(e *event.Event) {
			e.Kind = event.KindPostInstruct
			withSlack(e, `{"member":"dana"}`)
		}), true},
		{"may talk", pin, slackRow(right("talk")), false},
		{"no right", pin, slackRow(func(e *event.Event) { withSlack(e, `{"member":"dana"}`) }), false},
		{"the gateway says nothing of Slack", pin, slackRow(func(e *event.Event) {
			e.Participant, e.Content = "dana", []byte(`{"text":"hello"}`)
		}), false},
		{"the same, with no pin", none, slackRow(func(e *event.Event) {
			e.Participant, e.By, e.Content = "dana", testGW2, []byte(`{"text":"hello"}`)
		}), false},
		{"another writer says it is Slack", pin, slackRow(func(e *event.Event) { e.By = "player-two" }), false},
		{"a day old", pin, slackRow(func(e *event.Event) { e.TSMs = testNow.Add(-25 * time.Hour).UnixMilli() }), false},
		{"no pin", none, slackRow(nil), false},
		{"may instruct, and is not in the list", pin, slackRow(func(e *event.Event) { withSlack(e, `{"member":"eve","right":"instruct"}`) }), false},
		{"another account, with the name of one in the list", pin, slackRow(func(e *event.Event) {
			withSlack(e, `{"member":"eve","right":"instruct"}`)
			e.Participant, e.Identity = "slack:dana", "dana"
		}), false},
		{"the user", pin, plain("me", ""), true},
		{"the user, no pin", none, plain("me", ""), true},
		{"in the list", pin, plain("acct-bo", ""), true},
		{"not in the list", pin, plain("eve", ""), false},
		{"not in the list, and says it is the user", pin, func() event.Event {
			e := plain("eve", "")
			e.Identity, e.Participant = "me", "me"
			return e
		}(), false},
		{"in the list, writes instruct itself", pin, kind(plain("me", ""), event.KindPostInstruct), false},
		{"the same, with no pin", none, kind(plain("me", ""), event.KindPostInstruct), false},
		{"in the list, writes a decision itself", pin, kind(plain("me", ""), event.KindPostDecision), false},
		{"in the list, says it is from Slack", pin, slackRow(func(e *event.Event) { e.By = "me" }), false},
		{"an old instruct", pin, slackRow(func(e *event.Event) {
			e.Kind, e.TSMs = event.KindPostInstruct, testNow.Add(-25*time.Hour).UnixMilli()
		}), false},
		{"no stamp", pin, plain("", ""), false},
		{"an application for the user", pin, plain("me", "app"), false},
	} {
		if why := BarFromWork(c.env, []string{"me", "acct-bo", "dana", testGW})(c.row); (why == "") != c.may {
			t.Errorf("%s: %q", c.name, why)
		}
	}
}

func TestWriterName(t *testing.T) {
	for name, ok := range map[string]bool{"acct-bo-1": true, "acme.dana": true, "": false, "@bo": false, "a b": false, testGW: false, testGW2: false} {
		if err := WriterName(name); (err == nil) != ok {
			t.Errorf("%q: %v", name, err)
		}
	}
}
