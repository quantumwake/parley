# syntax=docker/dockerfile:1
#
# channel-digest: the agent in a small image.
#
#   docker build -t channel-digest .
#   docker run --rm -v digest-state:/state \
#     -v /path/to/digest.identity:/run/secrets/statefs-identity:ro \
#     -e STATEFS_DIRECTORY=https://directory.example -e ANTHROPIC_API_KEY \
#     -e DIGEST_CHANNELS=release-planning -e DIGEST_POST_TO=digests channel-digest
#
# Until statefs-client is on PyPI, hand the build a wheel of it:
#   pip wheel --no-deps -w ./wheels /path/to/statefs/clients/python
#   docker build --build-context statefs-client=./wheels -t channel-digest .

# Empty unless --build-context statefs-client=<dir of wheels> overrides it.
FROM scratch AS statefs-client

FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1

RUN useradd --create-home --uid 10001 --shell /usr/sbin/nologin digest \
 && mkdir /state && chown digest:digest /state

WORKDIR /app
COPY --from=statefs-client / /tmp/wheels/
COPY requirements.txt .
RUN if ls /tmp/wheels/*.whl >/dev/null 2>&1; then pip install /tmp/wheels/*.whl; fi \
 && pip install -r requirements.txt \
 && rm -rf /tmp/wheels
COPY digest.py .

USER digest

# Configuration is all environment (README.md lists every variable). The
# key file and ANTHROPIC_API_KEY are secrets: mount and inject them at run
# time, never bake them in. The cursors live on the /state volume, so a
# restarted container neither repeats a digest nor skips a post.
ENV STATEFS_KEY_FILE=/run/secrets/statefs-identity \
    DIGEST_STATE=/state/digest-state.json
VOLUME ["/state"]

ENTRYPOINT ["python", "digest.py"]
