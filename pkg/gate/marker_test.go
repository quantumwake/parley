package gate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// markerConformance is the contract of Marker: a question id is used once.
func markerConformance(t *testing.T, m Marker) {
	t.Helper()
	for i, want := range []bool{true, false, false} {
		ok, err := m.Use("01ABC")
		if err != nil || ok != want {
			t.Fatalf("use %d: %v %v, want %v", i, ok, err, want)
		}
	}

	if ok, err := m.Use("01DEF"); !ok || err != nil {
		t.Fatalf("another id: %v %v", ok, err)
	}
}

func TestMarkerConformance(t *testing.T) {
	markerConformance(t, &FakeMarker{})
	markerConformance(t, FileMarker{Dir: filepath.Join(t.TempDir(), "approvals-used"), Now: time.Now})
}

func TestFileMarkerRefuses(t *testing.T) {
	m := FileMarker{Dir: t.TempDir(), Now: time.Now}
	for _, bad := range []string{"", "../x", "a/b", strings.Repeat("a", 65)} {
		if _, err := m.Use(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}

	file := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(file, nil, 0o600)
	if _, err := (FileMarker{Dir: filepath.Join(file, "sub"), Now: time.Now}).Use("01A"); err == nil {
		t.Error("a directory under a file: no error")
	}

	ro := t.TempDir()
	_ = os.Chmod(ro, 0o500)
	defer os.Chmod(ro, 0o700)
	if _, err := (FileMarker{Dir: ro, Now: time.Now}).Use("01A"); err == nil && os.Geteuid() != 0 {
		t.Error("a directory that cannot be written: no error")
	}
}

func TestFakeApprovalsWithNoQuestion(t *testing.T) {
	f := &FakeApprovals{}
	ev, err := f.Evidence(context.Background(), "c", "01X", Merge)
	if err != nil || ev.Approved || !strings.Contains(ev.Line, "no row with this id") {
		t.Errorf("%+v %v", ev, err)
	}
}
