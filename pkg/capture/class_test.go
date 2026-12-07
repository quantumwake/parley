package capture

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/naming"
	"github.com/quantumwake/parley/pkg/spool"
	"github.com/quantumwake/parley/pkg/store"
)

// preClassStore is a store whose namespaces an older parley made: Open
// drops the class from the scope it was asked for, as that parley never
// wrote one.
type preClassStore struct{ *store.Fake }

func (s preClassStore) Open(ctx context.Context, name string, scope store.Scope) (store.Namespace, error) {
	old := store.Scope{}
	for k, v := range scope {
		if k != naming.ClassKey {
			old[k] = v
		}
	}

	return s.Fake.Open(ctx, name, old)
}

// A session recorded before the class, opened again by the push (a resume,
// a restarted daemon), gets the class a new session record has.
func TestPushClassifiesAPreClassSession(t *testing.T) {
	naming.ForgetClassAttempts()
	t.Cleanup(naming.ForgetClassAttempts)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sp := spool.Session{Dir: t.TempDir(), ID: "7d0c51c2-6a8a-4f63-9a0e-2f0c51b1c0de"}
	st := preClassStore{store.NewFake()}
	hooks(t, sp,
		HookInput{HookEventName: "SessionStart", CWD: "/repo", Source: "resume"},
		HookInput{HookEventName: "UserPromptSubmit", Prompt: "again"},
		HookInput{HookEventName: "SessionEnd", Reason: "prompt_input_exit"},
	)

	p := &Pusher{Store: st, Session: sp, Agent: "ren-agent-2", Name: "repo", Poll: 10 * time.Millisecond}
	if err := p.Run(ctx); err != nil {
		t.Fatal(err)
	}

	all, err := st.Find(ctx, store.Scope{"kind": "conversation"}, 0)
	if err != nil || len(all) != 1 {
		t.Fatalf("find: %v %v", all, err)
	}

	if got := all[0].Scope[naming.ClassKey]; !reflect.DeepEqual(got, naming.SessionClass()) {
		t.Fatalf("class = %#v, want %#v", got, naming.SessionClass())
	}
}
