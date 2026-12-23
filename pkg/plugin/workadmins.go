package plugin

// workadmins.go — who may close a claim for its holder (R83).
//
// A person who owns the channel, or who is an admin of the tenant, may close
// any open claim in it for its holder. Each reader folds the board, so each
// reader checks the closer against the directory: the member stamp (_by) on
// the close names who wrote it, and the directory names the channel's owner
// and the tenant's admins.
//
// The set is read when the board holds a close for another identity, and
// kept for adminTTL. When the directory cannot be reached, the last set read
// is used; with none, no such close counts (fail closed). When the set
// changes, the board is folded again from the start, so the closes of a
// person who is no longer an admin stop counting.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// adminTTL is how long a set read from the directory is used before it is
// read again.
var adminTTL = 10 * time.Minute

// adminTimeout bounds one read of the set.
var adminTimeout = 3 * time.Second

// adminPages bounds the pages of this seat's access view read to find the
// channel's owner.
const adminPages = 20

// channelAdmins answers the usernames that may close a claim for its holder
// in channel id, sorted, and whether a set was ever read. Tests replace it.
var channelAdmins = readChannelAdmins

// adminCache is the set as it was last read.
type adminCache struct {
	Names  []string `json:"names"`
	ReadMs int64    `json:"read_ms"`
	// TriedMs is the last read that failed, so a directory that cannot be
	// reached is not asked again on each fold.
	TriedMs int64 `json:"tried_ms,omitempty"`
}

// adminRetry is how long after a failed read the directory is asked again.
var adminRetry = time.Minute

func adminCachePath(env Env, id string) string {
	return filepath.Join(env.DataDir, "work", filepath.Base(id)+".admins.json")
}

func readChannelAdmins(ctx context.Context, env Env, id string) ([]string, bool) {
	var c adminCache
	have := false
	if env.DataDir != "" {
		if b, err := os.ReadFile(adminCachePath(env, id)); err == nil && json.Unmarshal(b, &c) == nil {
			have = c.ReadMs > 0
		}
	}
	if !have {
		c.Names = nil // names with no read time are not a set
	}

	if have && time.Since(time.UnixMilli(c.ReadMs)) < adminTTL {
		return c.Names, true
	}

	if c.TriedMs > 0 && time.Since(time.UnixMilli(c.TriedMs)) < adminRetry {
		return c.Names, have
	}

	ctx, cancel := context.WithTimeout(ctx, adminTimeout)
	defer cancel()
	names, err := fetchAdmins(ctx, env, id)
	if err != nil {
		logLine(env, "admins", err.Error())
		if env.DataDir != "" {
			c.TriedMs = time.Now().UnixMilli()
			_ = writeJSONFile(adminCachePath(env, id), c)
		}

		return c.Names, have
	}

	c = adminCache{Names: names, ReadMs: time.Now().UnixMilli()}
	if env.DataDir != "" {
		_ = writeJSONFile(adminCachePath(env, id), c)
	}

	return names, true
}

// fetchAdmins reads the set from the directory. Tests replace it.
var fetchAdmins = fetchChannelAdmins

// dirGet is one GET of the directory with the acting token, decoded.
type dirGet func(path string, out any) error

// fetchChannelAdmins reads the set from the directory with env's acting
// token.
func fetchChannelAdmins(ctx context.Context, env Env, id string) ([]string, error) {
	tok, err := actingToken(ctx, env)
	if err != nil {
		return nil, err
	}

	return adminsFrom(func(path string, out any) error {
		return directoryCall(ctx, env, http.MethodGet, path, tok, nil, out)
	}, env, id)
}

// adminMember is one row of the tenant's member directory, as the set
// reads it.
type adminMember struct {
	Username  string  `json:"username"`
	Kind      string  `json:"kind"`
	IsAdmin   bool    `json:"is_admin"`
	RetiredAt *string `json:"retired_at"`
}

// adminsFrom is the set: the live persons that are tenant admins, and the
// channel's owner when that is a live person. An agent or a service never
// counts, admin or owner.
func adminsFrom(get dirGet, env Env, id string) ([]string, error) {
	var members struct {
		Members []adminMember `json:"members"`
	}
	if err := get("/api/v1/tenant/members", &members); err != nil {
		return nil, err
	}

	persons := map[string]bool{}
	var names []string
	for _, m := range members.Members {
		name := strings.TrimSpace(m.Username)
		if name == "" || m.Kind != "person" || (m.RetiredAt != nil && *m.RetiredAt != "") {
			continue
		}

		persons[name] = true
		if m.IsAdmin {
			names = append(names, name)
		}
	}

	owner, err := channelOwner(get, env, id)
	if err != nil {
		return nil, err
	}
	if persons[owner] {
		names = append(names, owner)
	}

	slices.Sort(names)
	return slices.Compact(names), nil
}

// channelOwner is the username of channel id's owner, from this seat's own
// access view (the only one a member may read). "" when the view does not
// list the channel, or lists no owner.
func channelOwner(get dirGet, env Env, id string) (string, error) {
	cursor := ""
	for range adminPages {
		var page struct {
			Items []struct {
				Namespace string `json:"namespace"`
				Owner     string `json:"owner"`
			} `json:"items"`
			Next string `json:"next"`
		}

		path := "/api/v1/tenant/access/seat"
		if cursor != "" {
			path += "?cursor=" + url.QueryEscape(cursor)
		}
		if err := get(path, &page); err != nil {
			return "", err
		}

		for _, it := range page.Items {
			if it.Namespace == id {
				return strings.TrimSpace(it.Owner), nil
			}
		}

		if page.Next == "" || page.Next == cursor {
			return "", nil
		}
		cursor = page.Next
	}

	logLine(env, "admins", "the access view is longer than parley reads: the channel owner is not counted")
	return "", nil
}

// isChannelAdmin says name is in a set channelAdmins answered.
func isChannelAdmin(names []string, name string) bool {
	_, ok := slices.BinarySearch(names, strings.TrimSpace(name))
	return ok && strings.TrimSpace(name) != ""
}
