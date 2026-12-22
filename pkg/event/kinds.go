package event

import (
	"errors"
	"fmt"
	"sync"
)

// KindRule is a kind an extension adds to the ones the core knows
// (baseKinds), and whether a row of it needs the row it answers.
//
// Writes accept the base kinds and the registered ones; a kind nobody
// registered is ErrUnknownKind, so a post of an extension that is not
// there is refused (it fails closed), never written unchecked. Reads take
// any kind: a reader without the extension shows the row as a post of a
// kind it does not know, and folds nothing from it.
type KindRule struct {
	Kind           Kind
	RequiresParent bool
}

// ErrBaseKind is a registration of a kind the core already defines. An
// extension cannot change what a core kind means.
var ErrBaseKind = errors.New("event: a base kind cannot be registered")

var registry struct {
	sync.RWMutex
	rules map[Kind]KindRule
}

// RegisterKinds adds an extension's kinds. Registering the same rule again
// is allowed; a base kind, an empty kind, or one kind with two rules is an
// error, and then nothing is registered.
func RegisterKinds(rules ...KindRule) error {
	registry.Lock()
	defer registry.Unlock()

	for _, r := range rules {
		switch {
		case r.Kind == "":
			return ErrMissingKind
		case baseKinds[r.Kind]:
			return fmt.Errorf("%w: %q", ErrBaseKind, r.Kind)
		}

		if had, ok := registry.rules[r.Kind]; ok && had != r {
			return fmt.Errorf("event: the kind %q is registered with another rule", r.Kind)
		}
	}

	if registry.rules == nil {
		registry.rules = map[Kind]KindRule{}
	}

	for _, r := range rules {
		registry.rules[r.Kind] = r
	}

	return nil
}

// ForgetKinds removes registered kinds. It is for tests that show what a
// client without an extension does.
func ForgetKinds(kinds ...Kind) {
	registry.Lock()
	defer registry.Unlock()

	for _, k := range kinds {
		delete(registry.rules, k)
	}
}

// Known says a write of kind k is accepted: a base kind or a registered one.
func Known(k Kind) bool {
	if baseKinds[k] {
		return true
	}

	registry.RLock()
	defer registry.RUnlock()

	_, ok := registry.rules[k]
	return ok
}

func needsParent(k Kind) bool {
	if baseParent[k] {
		return true
	}

	registry.RLock()
	defer registry.RUnlock()

	return registry.rules[k].RequiresParent
}
