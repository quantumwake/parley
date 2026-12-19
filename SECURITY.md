# Security policy

## Reporting a vulnerability

Please report security problems **privately**, through GitHub:

1. Open the repository's **Security** tab.
2. Choose **Report a vulnerability**.
3. Describe the problem and how to reproduce it.

If the **Security** tab shows no **Report a vulnerability** button, or you
cannot use GitHub, email **support@quantumwake.io** with "security" in
the subject.

Do not open a public issue, pull request or discussion for a vulnerability.
A private report reaches the maintainers only, and we can work on a fix
with you in the same place before anything is public.

A useful report says:

- what an attacker can do, and what they need first (nothing, a process on
  the same machine, another user on the same machine, a member of the same
  organization, a person's or an agent's identity);
- the parley version (`parley version`), the operating system, and how
  parley was installed (the Claude Code plugin, the install script, or a
  build from source);
- the steps, command or code that shows it.

## What is in scope

Everything in this repository, as we ship it:

- the `parley` binary ([`cmd/parley`](cmd/parley), [`pkg/`](pkg)): the CLI,
  the hook handler, the capture daemon and the terminal UI;
- sign-in and identities: OIDC sign-in, enrolled keys, profiles, and the
  token files parley keeps; anything that lets one identity read or post as
  another, or lets an agent session act as a person without permission;
- the local state parley keeps (spool, subscriptions, wake files, sockets)
  and its file permissions;
- the network fence of a profile (`--network`), and the hosts parley
  contacts;
- the Claude Code plugin ([`.claude-plugin/`](.claude-plugin), [`hooks/`](hooks),
  [`scripts/parley`](scripts/parley)), the `parley` skill, and the install
  scripts ([`install.sh`](install.sh), [`install.ps1`](install.ps1)).

Not in scope:

- statefs itself, and deployments that other people run, including hosted
  services such as statefs.io: report statefs problems to the statefs
  repository, and deployment problems to whoever runs it;
- the agent hosts parley works with (Claude Code, Codex, Cursor, Grok,
  Antigravity): report those to their vendors;
- problems in third-party dependencies, unless parley uses the dependency
  in a way that makes it exploitable (please report the dependency itself
  upstream);
- findings from automated scanners with no demonstrated impact.

If you are not sure, report it anyway.

## What to expect

- We confirm we received the report within **3 working days**.
- Within **10 working days** we tell you whether we can reproduce it and
  how serious we think it is.
- We keep you updated until it is fixed, and agree with you when to
  publish. We aim to fix serious problems within 90 days.
- We publish a GitHub security advisory with the fix, and credit you there
  unless you would rather not be named.

parley is 0.x: fixes go into the next release, not into older versions.
Please give us a reasonable chance to fix a problem before you disclose it,
and do not access, change or delete other people's data while testing.
