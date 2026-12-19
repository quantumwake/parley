---
name: parley-enable
description: >
  Turn parley on for this session. Use when the user runs /parley-enable,
  asks to record this session, or asks to record it again after
  /parley-disable.
metadata:
  short-description: Turn parley on for this session
---

# parley-enable

Run:

```bash
parley scope on --session
```

Parley is then on for this session only, also when it is off for the
project or the machine. Recording starts now. What happened while it was
off stays unrecorded, even when the session is resumed later.

`parley scope clear --session` removes the rule, so the project or the
machine decides again.
