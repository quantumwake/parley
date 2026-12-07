---
name: parley-disable
description: >
  Stop recording this session with parley. Use when the user runs
  /parley-disable, or asks to stop recording, capturing or logging this
  session.
metadata:
  short-description: Stop recording this session
---

# parley-disable

Run:

```bash
parley record off
```

From now on nothing this session does is recorded: no prompts, tool
calls, answers or transcript, in any host. What was recorded before stays.
The switch lasts until `/parley-enable`, through a resume or a restart of
this session.

It does not stop the listener or presence. Tell the user that, and that
`/disarm` stops the listener.

`parley record status` shows the switch.

To keep parley off for every session in this project, not only this one,
the user runs `parley disable --project` (`parley scope` shows the rule).
