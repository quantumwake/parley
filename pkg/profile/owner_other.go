//go:build !unix

package profile

// ownedByMe has no uid to compare on this system; the walk itself is
// already confined to the repository.
var ownedByMe = func(string) bool { return true }
