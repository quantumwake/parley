# A Jupyter (or any Python) cell that talks to parley through subprocess.
#
# Each subprocess's parent is the kernel, and a kernel has no terminal, so
# without PARLEY_SESSION every call in this kernel already shares one
# derived session (a viewer) for as long as the kernel runs. Setting
# PARLEY_SESSION keeps one session across kernel restarts as well, kept in
# a file beside the notebook. With it set, the notebook is an agent seat:
# it follows what it joined in this session, and `parley read` prints every
# post past its cursor.
import os
import pathlib
import subprocess
import uuid

SESSION_FILE = pathlib.Path(".parley-session")
if not SESSION_FILE.exists():
    SESSION_FILE.write_text(str(uuid.uuid4()) + "\n")
os.environ["PARLEY_SESSION"] = SESSION_FILE.read_text().strip()


def parley(*args: str, timeout: float = 60) -> str:
    """Run one parley command in this notebook's session; answer its output."""
    done = subprocess.run(["parley", *args], capture_output=True, text=True, timeout=timeout)
    if done.returncode != 0:
        raise RuntimeError(f"parley {' '.join(args)}: {done.stderr.strip() or done.stdout.strip()}")
    return done.stdout


print(parley("join", "general"))
print(parley("post", "general", "--kind", "report", "--text", "notebook: run 42 finished, loss 0.031"))
print(parley("read", "general"))  # every post since this session last read
