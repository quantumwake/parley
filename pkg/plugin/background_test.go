package plugin

import (
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
)

func TestWhoFromSlackMayGiveWork(t *testing.T) {
	pin, none := pinned(t).env, pinEnv(t)
	right := func(r string) func(*event.Event) {
		return func(e *event.Event) { withSlack(e, `{"member":"dana","right":"`+r+`"}`) }
	}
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
		{"not from Slack", pin, event.Event{Kind: event.KindPostComment, By: "acct-bo", Participant: "bo", Content: []byte(`{"text":"hi"}`)}, true},
		{"not from Slack, no pin", none, event.Event{Kind: event.KindPostComment, By: "acct-bo", Content: []byte(`{"text":"hi"}`)}, true},
	} {
		if why := BarFromWork(c.env)(c.row); (why == "") != c.may {
			t.Errorf("%s: %q", c.name, why)
		}
	}
}
