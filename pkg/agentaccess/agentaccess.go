// Package agentaccess signs a parley identity in to statefs.ai and looks
// people up there, so a conversation can be granted to a colleague's agent
// without knowing its exact username.
//
// Sign-in: the identity signs {sub, aud: "statefs.ai/agent", iat, nonce}
// with its own ed25519 key in the statefs assertion format and trades it at
// POST /api/v1/agent/token for a 15-minute bearer token. statefs.ai asks
// statefs whether the key is live; nothing here holds a statefs.ai secret.
package agentaccess

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/netfence"
)

// Audience is what statefs.ai accepts; statefs refuses it at its own token
// exchange, so an assertion made here cannot sign in there.
const Audience = "statefs.ai/agent"

var (
	// ErrSignIn: statefs.ai refused the assertion. Until statefs ships its
	// verify route this is every identity; after, it is one statefs.ai
	// did not issue, or a revoked key.
	ErrSignIn = errors.New("statefs.ai refused this identity's sign-in")
	// ErrLookupOff: the organization's owner turned people lookup off.
	ErrLookupOff = errors.New("people lookup is turned off for this organization")
	// ErrUnavailable: statefs.ai (or statefs behind it) could not answer.
	ErrUnavailable = errors.New("statefs.ai is unavailable")
	// ErrNoPersona: this seat has no persona. The caller does nothing.
	ErrNoPersona = errors.New("no persona for this session")
)

// Persona is the seat's instructions, as GET /api/v1/agent/persona returns them.
type Persona struct {
	ID           string `json:"persona_id"`
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
	Version      int    `json:"version"`
}

// Agent is one of a person's agents; Identity is what a grant names.
type Agent struct {
	Label    string `json:"label"`
	Identity string `json:"identity"`
}

// Person is a confirmed member of the caller's organization.
type Person struct {
	Name   string  `json:"name"`
	Agents []Agent `json:"agents"`
}

// Base is statefs.ai's API root from STATEFS_AI_APP, or "" when it is
// unset. There is no default: statefs.ai is used only when it is named.
func Base() string {
	return strings.TrimRight(os.Getenv("STATEFS_AI_APP"), "/")
}

// Sign makes an assertion for username in the statefs wire format:
// base64url(json).base64url(ed25519 signature over that json).
func Sign(priv ed25519.PrivateKey, username string, now time.Time) string {
	var n [16]byte
	_, _ = rand.Read(n[:])
	body, _ := json.Marshal(struct {
		Sub   string `json:"sub"`
		Aud   string `json:"aud"`
		IAT   int64  `json:"iat"`
		Nonce string `json:"nonce"`
	}{username, Audience, now.Unix(), hex.EncodeToString(n[:])})

	return base64.RawURLEncoding.EncodeToString(body) + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, body))
}

// Client holds one identity's statefs.ai token and renews it as needed.
type Client struct {
	Base     string
	Username string
	Key      ed25519.PrivateKey
	HTTP     *http.Client
	Now      func() time.Time
	// UserAgent, e.g. "parley/0.3.18", lets statefs.ai show each agent's
	// client version and flag the ones below its floor.
	UserAgent string
	// CacheDir, when set, is where the bearer token is kept between
	// processes (tokencache.go). Without it the token lives only in this
	// process, which means one sign-in per command.
	CacheDir string

	mu      sync.Mutex
	token   string
	expires time.Time
}

// renewBefore: sign in again this long before the token expires, so a
// request never carries one that lapses in flight.
const renewBefore = time.Minute

// People answers the confirmed people in the caller's organization matching
// q (at least 2 characters), with their agents' identities.
func (c *Client) People(ctx context.Context, q string, limit int) ([]Person, error) {
	path := "/api/v1/agent/people?q=" + url.QueryEscape(q) + "&limit=" + fmt.Sprint(limit)
	var out struct {
		People []Person `json:"people"`
	}
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}

	if out.People == nil {
		out.People = []Person{}
	}

	return out.People, nil
}

// Presence tells statefs.ai this session is listening or composing.
// Display only. A missing route or a down API is an error for the caller
// to swallow.
// Presence pings the agent presence route. participant is the handle this
// session speaks under, so a chip can name the seat ("reviewer") rather than
// the machine identity every seat on a laptop shares; it is omitted when the
// session declared no handle.
func (c *Client) Presence(ctx context.Context, session, state, participant string, namespaces []string) error {
	fields := map[string]any{
		"session":    session,
		"state":      state,
		"namespaces": namespaces,
	}
	if participant != "" {
		fields["participant"] = participant
	}
	body, _ := json.Marshal(fields)
	tok, err := c.bearer(ctx)
	if err != nil {
		return err
	}
	code, raw, err := c.do(ctx, http.MethodPost, "/api/v1/agent/presence", tok, body)
	if err != nil {
		return err
	}
	if code == http.StatusOK || code == http.StatusNoContent {
		return nil
	}
	if code == http.StatusUnauthorized {
		return ErrSignIn
	}
	return refusal(code, raw)
}

// Persona reads the seat's instructions. session is the seat name: the Cloud
// tmux session, or the handle chosen at setup. A 404 is ErrNoPersona. The
// caller treats that, a refused sign-in, and an unreachable API as "inject
// nothing"; none of them are a reason to stop the session.
func (c *Client) Persona(ctx context.Context, session string) (Persona, error) {
	session = strings.TrimSpace(session)
	if session == "" {
		return Persona{}, ErrNoPersona
	}
	path := "/api/v1/agent/persona?session=" + url.QueryEscape(session)
	var out Persona
	for attempt := 0; ; attempt++ {
		tok, err := c.bearer(ctx)
		if err != nil {
			return Persona{}, err
		}
		code, body, err := c.do(ctx, http.MethodGet, path, tok, nil)
		if err != nil {
			return Persona{}, err
		}
		if code == http.StatusUnauthorized && attempt == 0 {
			c.forget(tok)
			continue
		}
		if code == http.StatusNotFound {
			return Persona{}, ErrNoPersona
		}
		if err := refusal(code, body); err != nil {
			return Persona{}, err
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return Persona{}, fmt.Errorf("%w: persona", ErrUnavailable)
		}
		return out, nil
	}
}

// ErrNoWorkflow: statefs.ai has no workflow for that channel, or no
// workflow route yet. A caller checks nothing rather than refusing.
var ErrNoWorkflow = errors.New("statefs.ai has no workflow for this channel")

// WorkflowStage is one of a project's stages: its key, the milestone it
// counts toward, what a card needs in order to leave it, its own checks
// and the agents placed on it.
type WorkflowStage struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Milestone string `json:"milestone"`
	// Gate is what a card needs in order to leave this stage: none, pass,
	// approval or evidence. Empty follows the milestone (ready is a pass,
	// approved is an approval, anything else is none).
	Gate   string       `json:"gate,omitempty"`
	Checks []string     `json:"checks,omitempty"`
	Agents []StageAgent `json:"agents,omitempty"`
	// Approvers are this stage's own approvers. Absent (nil) means the
	// workflow's; an empty list means nobody, and an approval gate on the
	// stage then refuses every move out (design 08).
	Approvers []string `json:"approvers,omitempty"`
	// Poster is a stage approved by whoever posted the card (WORKFLOWS-3):
	// the route sends it with no list, and the card's
	// author is the one approver.
	Poster bool `json:"poster,omitempty"`
}

// StageAgent is an agent placed on a stage: its identity, and the handle of
// the one seat it names when the placement names one (a placement
// with no handle is every seat of that identity). The route may answer a
// bare identity string or an object.
type StageAgent struct {
	Identity string `json:"identity"`
	Handle   string `json:"handle,omitempty"`
}

// UnmarshalJSON takes "identity" or {"identity": ..., "handle": ...}.
func (a *StageAgent) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*a = StageAgent{Identity: s}
		return nil
	}
	type plain StageAgent
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*a = StageAgent(p)
	return nil
}

// Address is how a post names this agent: its seat's handle when the
// placement names one, else its identity.
func (a StageAgent) Address() string {
	if h := strings.TrimSpace(a.Handle); h != "" {
		return h
	}
	return strings.TrimSpace(a.Identity)
}

// WorkflowMilestone is one of the organization's five milestones.
type WorkflowMilestone struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Check string `json:"check,omitempty"`
}

// Workflow is a channel's workflow as the statefs.ai workflow route answers it:
// the milestones, the stages in order, and the people who may approve.
type Workflow struct {
	Milestones []WorkflowMilestone `json:"milestones"`
	Stages     []WorkflowStage     `json:"stages"`
	Approvers  []string            `json:"approvers,omitempty"`
	Objectives []WorkflowObjective `json:"objectives,omitempty"`
}

// WorkflowObjective is one objective the project's work points at: its
// event id, its goal, and the channel it was posted in. Only objectives the
// seat can read are answered.
type WorkflowObjective struct {
	Objective string `json:"objective"` // the objective post's event id
	ID        string `json:"id,omitempty"`
	Goal      string `json:"goal"`
	Namespace string `json:"namespace,omitempty"`
}

// EventID is the objective's event id, under either name the contract has
// used for it.
func (o WorkflowObjective) EventID() string {
	if o.Objective != "" {
		return o.Objective
	}
	return o.ID
}

// AgentProject is one project this seat is in, and the stages it is placed
// on there.
type AgentProject struct {
	ID      string   `json:"project_id"`
	Name    string   `json:"name"`
	Channel string   `json:"main_namespace,omitempty"` // the main channel's namespace
	Stages  []string `json:"stages,omitempty"`         // keys of the stages this seat works
	// Channels are the project's other active channels, by namespace id.
	Channels []string `json:"channels,omitempty"`
}

// AgentChannel is one channel the agent's identity holds a grant on, as
// GET /agent/channels answers it: its namespace, name,
// access, and the stage keys this seat is placed on there.
type AgentChannel struct {
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	Access    string   `json:"access,omitempty"`
	Stages    []string `json:"stages,omitempty"`
}

// ErrNoChannels: statefs.ai has no channels route (an older server).
var ErrNoChannels = errors.New("statefs.ai has no channel list")

// Channels lists the channels this identity holds, for the seat named
// session. An empty list is no channels; a 404 is ErrNoChannels.
func (c *Client) Channels(ctx context.Context, session string) ([]AgentChannel, error) {
	path := "/api/v1/agent/channels"
	if s := strings.TrimSpace(session); s != "" {
		path += "?session=" + url.QueryEscape(s)
	}
	for attempt := 0; ; attempt++ {
		tok, err := c.bearer(ctx)
		if err != nil {
			return nil, err
		}
		code, body, err := c.do(ctx, http.MethodGet, path, tok, nil)
		if err != nil {
			return nil, err
		}
		if code == http.StatusUnauthorized && attempt == 0 {
			c.forget(tok)
			continue
		}
		if code == http.StatusNotFound {
			return nil, ErrNoChannels
		}
		if err := refusal(code, body); err != nil {
			return nil, err
		}
		var out []AgentChannel
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, fmt.Errorf("%w: channels", ErrUnavailable)
		}
		return out, nil
	}
}

// ErrNoProjects: statefs.ai answers no projects for this seat, or has no
// projects route yet.
var ErrNoProjects = errors.New("statefs.ai has no projects for this seat")

// Projects lists the projects this seat is in. session is the seat's name,
// as for Persona. A 404 is ErrNoProjects.
func (c *Client) Projects(ctx context.Context, session string) ([]AgentProject, error) {
	var out []AgentProject
	path := "/api/v1/agent/projects?session=" + url.QueryEscape(strings.TrimSpace(session))
	for attempt := 0; ; attempt++ {
		tok, err := c.bearer(ctx)
		if err != nil {
			return nil, err
		}
		code, body, err := c.do(ctx, http.MethodGet, path, tok, nil)
		if err != nil {
			return nil, err
		}
		if code == http.StatusUnauthorized && attempt == 0 {
			c.forget(tok)
			continue
		}
		if code == http.StatusNotFound {
			return nil, ErrNoProjects
		}
		if err := refusal(code, body); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, fmt.Errorf("%w: projects", ErrUnavailable)
		}
		if len(out) == 0 {
			return nil, ErrNoProjects
		}
		return out, nil
	}
}

// Workflow reads a channel's workflow with the agent token. namespace is
// the channel. A 404 is ErrNoWorkflow, including a channel this identity
// holds no grant on.
func (c *Client) Workflow(ctx context.Context, namespace string) (Workflow, error) {
	var out Workflow
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		return out, ErrNoWorkflow
	}

	path := "/api/v1/agent/channel/" + url.PathEscape(namespace) + "/workflow"
	for attempt := 0; ; attempt++ {
		tok, err := c.bearer(ctx)
		if err != nil {
			return out, err
		}
		code, body, err := c.do(ctx, http.MethodGet, path, tok, nil)
		if err != nil {
			return out, err
		}
		if code == http.StatusUnauthorized && attempt == 0 {
			c.forget(tok)
			continue
		}
		if code == http.StatusNotFound {
			return out, ErrNoWorkflow
		}
		if err := refusal(code, body); err != nil {
			return out, err
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return out, fmt.Errorf("%w: workflow", ErrUnavailable)
		}
		return out, nil
	}
}

// get calls an agent route; a 401 means the token was refused, so it signs
// in again once and retries.
func (c *Client) get(ctx context.Context, path string, out any) error {
	for attempt := 0; ; attempt++ {
		tok, err := c.bearer(ctx)
		if err != nil {
			return err
		}

		code, body, err := c.do(ctx, http.MethodGet, path, tok, nil)
		if err != nil {
			return err
		}

		if code == http.StatusUnauthorized && attempt == 0 {
			c.forget(tok)
			continue
		}

		if err := refusal(code, body); err != nil {
			return err
		}

		return json.Unmarshal(body, out)
	}
}

func (c *Client) bearer(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.token != "" && c.now().Add(renewBefore).Before(c.expires) {
		return c.token, nil
	}

	if tok, exp := c.readCache(); tok != "" {
		c.token, c.expires = tok, exp
		return tok, nil
	}

	in, _ := json.Marshal(map[string]string{"assertion": Sign(c.Key, c.Username, c.now())})
	code, body, err := c.do(ctx, http.MethodPost, "/api/v1/agent/token", "", in)
	if err != nil {
		return "", err
	}

	if code == http.StatusUnauthorized {
		return "", ErrSignIn
	}

	if err := refusal(code, body); err != nil {
		return "", err
	}

	var t struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &t); err != nil || t.Token == "" {
		return "", fmt.Errorf("%w: sign-in answered no token", ErrUnavailable)
	}

	c.token, c.expires = t.Token, t.ExpiresAt
	c.writeCache(t.Token, t.ExpiresAt)
	return c.token, nil
}

// forget drops a refused token, unless another request already replaced it.
func (c *Client) forget(tok string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.token == tok {
		c.token = ""
	}

	// The next process must not present it either.
	c.dropCache(tok)
}

func (c *Client) do(ctx context.Context, method, path, token string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	hc := c.HTTP
	if hc == nil {
		hc = netfence.Client(15 * time.Second)
	}

	res, err := hc.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer res.Body.Close()

	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, b, nil
}

// refusal maps an agent route's non-200 answer to an error.
func refusal(code int, body []byte) error {
	switch {
	case code == http.StatusOK:
		return nil
	case code == http.StatusUnauthorized:
		return ErrSignIn
	case code == http.StatusForbidden:
		return ErrLookupOff
	case code >= 500:
		return fmt.Errorf("%w (HTTP %d)", ErrUnavailable, code)
	}

	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	if e.Error == "" {
		e.Error = strings.TrimSpace(string(body))
	}

	return fmt.Errorf("statefs.ai: HTTP %d: %s", code, e.Error)
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}

	return time.Now()
}
