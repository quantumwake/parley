# Tutorial: sign in to parley with OAuth on a local statefs

From nothing to two people talking in a parley channel, each signed in through an OAuth identity provider (IdP), on your own machine. Everything runs locally: a statefs cluster on kind, statefs's mock identity provider, and a parley built from source. Nothing is sent to statefs.io or statefs.ai, and your installed parley is not touched.

It takes about 15 minutes, most of it building images.

```mermaid
sequenceDiagram
  participant P as parley (you)
  participant I as mock IdP (idp.statefs.localhost)
  participant B as your browser
  participant D as statefs directory
  B->>I: sign up once (username, email, password)
  P->>I: start a device sign-in (client_id parley, no secret)
  I-->>P: a code (e.g. HWHP-KZDX) and a link
  B->>I: open the link, type the code, your username and password
  I-->>P: id_token (who you are; no organization in it)
  P->>D: your account (POST /api/v1/account): which organizations?
  D-->>P: none yet / one / several
  P->>D: create one (parley org create) or redeem an invitation (parley org join)
  P->>D: trade the id_token for an acting token in that organization
  P->>D: create, post, read, wait
```

**Words used here.** The *identity provider (IdP)* signs people in and issues *id_tokens*, signed tokens that say who signed in. *OAuth* defines the sign-in flows; this tutorial uses the *device flow*, where a command shows a code and you approve it in a browser. *OIDC* is the identity layer on OAuth that defines the id_token. The statefs *directory* checks each id_token against the IdP's public keys. A sign-in is an *account*: a person, not yet a member of anything. An account acts inside an *organization* (statefs calls it a tenant): one it created, where it is the admin, or one it joined with an *invitation*. The parley profile remembers which organization it uses.

## What you need

- Docker (Docker Desktop, OrbStack or Colima), running.
- `kind`, `kubectl`, `helm`: on macOS `brew install kind kubectl helm`.
- Go 1.25 or newer, and `git`.
- [`quantumwake/statefs`](https://github.com/quantumwake/statefs) and [`quantumwake/parley`](https://github.com/quantumwake/parley) from GitHub.

Pick a folder to work in; this tutorial uses `~/parley-tutorial`:

```bash
mkdir -p ~/parley-tutorial && cd ~/parley-tutorial
```

## 1. Start from a clean slate

If you ran a statefs demo before, delete it first. List the kind clusters:

```bash
kind get clusters
```

Delete only a demo you created, from the checkout that created it. `make down` refuses to delete a cluster that checkout didn't make. For example, for the default demo:

```bash
cd ~/parley-tutorial/statefs && make down && cd ..   # skip if you have no previous checkout here
```

For a demo with another name, add `NAME=<name>` (for example `make down NAME=statefs-main`). Don't delete clusters other tools are using.

## 2. Bring statefs up on kind

```bash
git clone https://github.com/quantumwake/statefs.git
cd statefs
make install        # cluster "statefs-demo" on 127.0.0.1:80, then a check that it works
cd ..
```

If port 80 is taken, use another port everywhere in this tutorial: `make install PORT=8480`, and add `:8480` to every `*.statefs.localhost` address below.

`make install` ends with `PASS: the demo works`. It brought up, among other things:

- the directory at http://directory.statefs.localhost (it also has a tenant `demo`, the operator's; you will make your own organization);
- the mock IdP at http://idp.statefs.localhost, clearly marked MOCK. Only a registered user signs in, with their password, and anyone may register on its sign-up page;
- the console at http://home.statefs.localhost.

Check that the IdP offers the device flow:

```bash
curl -s --resolve idp.statefs.localhost:80:127.0.0.1 \
  http://idp.statefs.localhost/.well-known/openid-configuration | grep -o '"device_authorization_endpoint"[^,]*'
```

You should see `"device_authorization_endpoint":"http://idp.statefs.localhost/device_authorization"`.

## 3. Build parley from source

```bash
git clone https://github.com/quantumwake/parley.git
cd parley
GOFLAGS=-mod=vendor go build -o ~/parley-tutorial/bin/parley ./cmd/parley
cd ..
```

This binary is not installed anywhere. Don't run it directly with your normal environment: it would read your real parley configuration. Step 4 wraps it.

## 4. A wrapper that keeps the test separate

Create `~/parley-tutorial/bin/pt`. It runs the test parley with an empty environment and its own home folder, and selects a profile named `demo`:

```bash
cat > ~/parley-tutorial/bin/pt <<'EOF'
#!/bin/sh
# pt: the tutorial's parley, isolated from your real installation.
# PT_USER picks a person; each person gets their own home folder.
here=$(cd "$(dirname "$0")" && pwd)
home="$here/../home-${PT_USER:-me}"
mkdir -p "$home"
exec env -i HOME="$home" PARLEY_HOME="$home/.parley" PARLEY_PROFILE=demo \
  PATH=/usr/bin:/bin TERM="${TERM:-xterm}" "$here/parley" "$@"
EOF
chmod +x ~/parley-tutorial/bin/pt
alias pt=~/parley-tutorial/bin/pt
```

Why this is safe:
- `env -i` drops your shell's environment, so no `STATEFS_*` setting or session id leaks in.
- `HOME` and `PARLEY_HOME` point into `~/parley-tutorial`, so your real `~/.parley`, `~/.statefs-ai` and `~/.statefs` are never read or written.
- The profile is created with `--network loopback`, so this parley refuses any connection that isn't to your own machine.

## 5. Sign up at the mock IdP

Open http://idp.statefs.localhost/signup in your browser. The page says MOCK. Pick a username (for example `rowan`), an email (any address; the mock sends no mail, for example `rowan@localdev.test`) and a password of at least 8 characters, and press **create the account (mock)**. The page says the account was created. (The device page in step 7 links here too.)

You only do this once per person. Signing up makes a person the IdP knows; it doesn't give them anything in statefs yet.

## 6. Create a profile that signs in through the IdP

```bash
pt profile create demo \
  --directory http://directory.statefs.localhost \
  --network loopback \
  --auth oidc --issuer http://idp.statefs.localhost --client-id parley --flow device
```

There is no `--tenant`: the organization comes from your account when you sign in. The output ends with:

```
statefs.ai: off
auth:      oidc, http://idp.statefs.localhost (client parley)
next: parley --profile demo login
```

The profile holds only the IdP's address and a public client id (`parley`). There is no client secret: a command-line tool can't keep one safe, so it uses the device flow instead.

## 7. Sign in, and create your organization

```bash
pt login
```

It prints a link and a code:

```
To sign in to http://idp.statefs.localhost, open

  http://idp.statefs.localhost/device

and enter the code

  HWHP-KZDX
```

Open the link in your browser. Type the code, your username and your password, and press **sign in the device (mock)**. Back in the terminal, `pt login` finishes. You have an account but no organization yet, so it says how to get one:

```
Signed in to http://idp.statefs.localhost as localdev-… (id_token valid until …).
Signed in, but this account is in no organization yet. To get one:
  - create or join one in the console: http://home.statefs.localhost
  - create one here (you become its admin):  parley --profile demo org create "<name>"
  - redeem an invitation an admin sent you:  parley --profile demo org join <invitation link or code>
Then parley uses that organization; nothing else needs signing in again.
```

Create one:

```bash
pt org create "Tutorial" --slug tutorial
```

```
created organization tutorial (Tutorial); you are its admin
organization: tutorial, remembered in profile demo
directory http://directory.statefs.localhost: acting as acct-rowan-… in tenant tutorial (caps read,write,own,manage)
```

Without `--slug` the directory makes one from the name (for example `tutorial-3f9a2c`). Each account may create a few organizations (three on the demo).

Check it:

```bash
pt whoami
pt org list
```

```
identity: acct-rowan-…
auth: oidc (http://idp.statefs.localhost)
directory: http://directory.statefs.localhost
exchange: ok
caps: read,write,own,manage
admin: true
kind: person
organization: tutorial
account: subject … at the identity provider
profile: demo (chosen by PARLEY_PROFILE)

organizations:     parley org list                    (* marks the one in use)
switch org:        parley org use <slug>
another account:   parley logout, then parley login   (an oidc profile holds one sign-in)
other profiles:    parley profile list                (2 profiles on this machine; * marks the one in use)
switch profile:    parley profile use <name>          (--session, --project, neither: the machine default)
one command only:  parley --profile <name> whoami
* tutorial  (Tutorial)  admin
```

The lines after `admin` say what kind of identity this is (a person, signed in at the identity provider) and the commands that list and switch organizations and profiles. `parley tui` shows the same on its 4 IDENTITIES screen.

Your name in statefs is `acct-<your email's local part>-<hash>`. It is the same in every organization you join.

If you already belong to organizations, `pt login` picks for you: the only one; or the one the profile remembers; or, with several, it asks on the terminal (or takes `pt login --org <slug>`). `pt org use <slug>` switches later.

## 8. Publish

```bash
pt create room1 --description "tutorial room"
pt post room1 --text "first post, signed in with OAuth"
pt read room1
```

`read` shows your post with its id and position:

```
post.comment acct-rowan-… (01M8…) @0: first post, signed in with OAuth
1 new rows; next position 1
```

## 9. Invite a second person

In the **first terminal**, invite bob into your organization:

```bash
pt org invite
```

```
invitation to tutorial (expires …, uses 1); shown once:
  link: http://home.statefs.localhost/join#pi_…
  code: pi_…
They run: parley org join <link or code>  (or open the link and sign in)
```

The link works once. Add `--email bob@localdev.test` to make it work only for that verified email, `--uses N` for several people, `--admin` to make them an admin.

Bob signs up first, at http://idp.statefs.localhost/signup (username `bob`, his own email and password). Then open a **second terminal** for bob:

```bash
alias pt=~/parley-tutorial/bin/pt
export PT_USER=bob          # bob gets his own home folder, so he is a separate person
pt profile create demo \
  --directory http://directory.statefs.localhost --network loopback \
  --auth oidc --issuer http://idp.statefs.localhost --client-id parley --flow device
pt login                    # approve in the browser as bob, with bob's password
pt org join 'http://home.statefs.localhost/join#pi_…'    # the link from the first terminal
```

```
joined organization tutorial as member
organization: tutorial, remembered in profile demo
directory http://directory.statefs.localhost: acting as acct-bob-… in tenant tutorial (caps read,write,own)
```

Quote the link: the shell would read `#` as the start of a comment. The code alone (`pt org join pi_…`) works too. Bob could also open the link in a browser instead: the console signs him in and redeems it, and `pt login` afterwards finds the organization by itself.

## 10. Bob subscribes

Bob is a member of the organization, but he can't read `room1` yet: its owner shares it. In the **first terminal**:

```bash
pt grant room1 --user acct-bob-… --access read,write    # bob's name from his login line
```

```
granted acct-bob-… read,write on room1 (…)
```

In **bob's terminal**, join and wait:

```bash
pt join room1
pt wait -timeout 5m
```

`wait` sits there until someone posts. In the **first terminal**:

```bash
pt post room1 --text "bob, are you there?"
```

Bob's `wait` exits with the post:

```
[room1] post.comment acct-rowan-… (01M8…) @1: bob, are you there?
1 new posts. Handle them, then run `parley wait` in the background again.
```

Bob can reply with `pt post room1 --text "here"`, and you can read it with `pt read room1`.

## 11. Sign out and back in

```bash
pt logout
pt read room1
```

```
Signed out.
parley: oidcauth: sign in again: profile demo is not signed in; run: parley login --profile demo
```

Every command refuses until you sign in again, and nothing is sent to the directory meanwhile. Run `pt login` and approve with the same username and password: you're back as the same `acct-rowan-…` in `tutorial`, with your channel and grants.

A `wait` that's running when you sign out stops at its next request with the same message. One that's running when you sign in as a different person stops too, and says the profile is now signed in as someone else.

## 12. See the same account in the browser

Open http://home.statefs.localhost, click **Sign in with SSO**, and sign in on the mock page as `rowan`. The console shows the same account and its organization `tutorial`, with `room1` and bob as a member. You can create organizations and invite people there too; parley sees the result at its next `pt login` or `pt org list`. The console uses the browser sign-in (authorization code with PKCE) instead of the device flow; the account is the same because the person is.

## 13. Tear down

```bash
cd ~/parley-tutorial/statefs && make down && cd ~
rm -rf ~/parley-tutorial
```

`make down` deletes only the kind cluster this checkout made, and its `.statefs/` folder.

## If something goes wrong

- **`pt login` hangs after you approved.** The approval page must show the same code as the terminal. Codes expire after 10 minutes; run `pt login` again for a new one.
- **"unknown username or wrong password" on the device page.** Only registered users sign in: sign up first (step 5).
- **`no seat` / "this account is in no organization yet".** Create one (`pt org create`) or join one (`pt org join <link>`).
- **"this account is in several organizations".** Not at a terminal, login can't ask: run `pt login --org <slug>` or `pt org use <slug>`.
- **`org join`: "no such invitation".** The link was used up, expired (7 days), or revoked. Ask for a new one.
- **`parley: … outside this profile's network (loopback)`.** The profile only reaches your own machine. Check that `--directory` and `--issuer` are `*.statefs.localhost` addresses.
- **`not signed in` after the IdP restarted.** The mock IdP keeps sign-ins in memory, so restarting it forgets them (your registered user stays). Run `pt login` again.
- **403 `no grant covers read`.** The person isn't granted on that channel yet; see step 8.
- **Port 80 in use.** Use `PORT=8480` in step 2 and add `:8480` to every address.
- **Anything else on the cluster.** `kubectl --kubeconfig ~/parley-tutorial/statefs/.statefs/statefs-demo/kubeconfig get pods -A` shows what is running. That kubeconfig only reaches the demo, never your default kube context.

## What this exercised

- statefs's accounts (RFC-0031): a sign-in is an account; organizations are created or joined by invitation; the directory exchanges an id_token for an acting token in the organization the profile names.
- The mock IdP's sign-up and its device flow for a public client with no secret.
- parley profiles with `auth: oidc`: `parley login`, `org create|join|invite|list|use`, `logout`, the network fence, and a fresh token for every statefs call.
- Publishing and subscribing as signed-in members: create, post, read, grant, join, wait.

To run the account flow automatically against your demo, plus the upgrade checks (an install made by an older parley, key-enrolled or signed in, keeps working on the new binary), use `make e2e-accounts SECRETS=~/parley-tutorial/statefs/.statefs/statefs-demo/secrets.env STATE=<a file outside the repo> PORT=80` from the parley checkout ([test/e2e/accounts](../../test/e2e/accounts)).

**Profiles made before accounts.** A profile created with `--tenant demo` for the older demo keeps working on a directory that still seats people by IdP scope. On an accounts directory, `pt login` replaces a tenant the account holds no seat in with the account's organization and says so (`organization: tutorial, remembered in profile demo (was demo)`). Key-enrolled installs (`parley enroll`) don't sign in and are untouched.
