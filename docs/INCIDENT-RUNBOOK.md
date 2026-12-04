# Resource-exhaustion incident runbook

What to do when a riff instance stops responding, and how to find out
who did it.

This exists because the failure mode is silent. An instance that is out
of memory is killed by the kernel: no panic, no `500`, no stack trace,
no log line — the process simply disappears and the machine stops
answering. An instance whose only CPU is saturated by a request flood
answers every request slowly, so there is no error to find either. Both
present as "the machine became unusable", which is where the
investigation has to start from.

---

## 1. Triage (first 2 minutes)

```bash
# Is the machine even up?
fly status -a ravine
fly machine list -a ravine

# What is the platform reporting?
fly checks list -a ravine
```

If the health check is failing, Fly's edge has already stopped sending
traffic, so the machine is not being attacked *right now* — it is
recovering. Read the logs for the window when it was:

```bash
fly logs -a ravine | head -500
```

**Look for these lines, in this order:**

| Log line | Meaning |
| --- | --- |
| `guard: refused` | A bound refused a request. `address` and `reason` name the attacker and the vector. |
| `guard: ledger` / `guard: offender` | The periodic attribution summary. The heaviest addresses are listed first. |
| `Killed` / `out of memory` / `OOM` | The kernel killed the process. Nothing in the app log will explain it — go to §3. |
| `connect handler failed` | A handler returned a 5xx. |
| `guard: resource bounds are in force` | Present at every boot. Its ABSENCE means the guard is not installed. |

```bash
# Everything the guard refused, most recent last:
fly logs -a ravine | grep 'guard: refused' | tail -100

# Who the guard considers the heaviest offenders right now:
fly logs -a ravine | grep 'guard: offender'
```

---

## 2. Attribution

The `guard: offender` lines are the answer to "who did this":

```
guard: offender address=203.0.113.42 requests=18422 refusals=17980 bytes=2147483648 top_path=/api/v1/memo last_seen=2026-12-04T09:14:02Z
```

Read it as: this address made 18 422 requests, 17 980 were refused, it
sent 2 GiB, and it was after `/api/v1/memo`.

`reason` on a `guard: refused` line names the vector:

| `reason` | Vector | Bound |
| --- | --- | --- |
| `body_too_large` | Oversized request body | `RIFF_GUARD_MAX_BODY_BYTES` / `RIFF_GUARD_MAX_UPLOAD_BYTES` |
| `too_many_in_flight` | Slow-request / connection flood | `RIFF_GUARD_MAX_INFLIGHT_CLIENT` / `RIFF_GUARD_MAX_INFLIGHT_TOTAL` |

Cross-check against what the instance was doing when it died:

```bash
# Was it a memory problem?
fly logs -a ravine | grep -iE 'killed|oom|out of memory'

# Or was it a CPU problem? (a flood of slow requests pins the single core)
fly logs -a ravine | grep -c 'guard: refused'
```

**A high `refusals` count with a low `bytes` total is a CPU/concurrency
attack. A high `bytes` total is a memory attack.**

---

## 3. If the process was OOM-killed

The app log cannot tell you why, because there is no "why" to log — the
process was killed from outside. What it CAN tell you is what was
happening in the seconds before:

```bash
fly logs -a ravine | grep -B50 -iE 'killed|oom' | grep 'guard:'
```

A memory attack's fingerprint is a `body_too_large` refusal, or a large
`bytes` figure on the offender line, immediately before the kill.

The machine's own view:

```bash
fly ssh console -a ravine -C 'dmesg -T | tail -30'
fly ssh console -a ravine -C 'cat /sys/fs/cgroup/memory.max'
fly ssh console -a ravine -C 'cat /sys/fs/cgroup/memory.peak 2>/dev/null'
```

Confirm the Go runtime limit is actually in force — an unset
`GOMEMLIMIT` is what turns a memory spike into a kill:

```bash
fly ssh console -a ravine -C 'tr "\0" "\n" < /proc/$(pgrep -f "riff serve" | head -1)/environ | grep GOMEMLIMIT'
```

An empty result means the collector has no ceiling and the process will
be killed again by the next spike.

---

## 4. Confirm the bounds are actually installed

Every boot logs this line. If it is missing, the guard is not running
and nothing below applies:

```bash
fly logs -a ravine | grep 'guard: resource bounds are in force'
```

Expected shape:

```
guard: resource bounds are in force max_body_bytes=1048576 max_upload_bytes=41943040 max_inflight_per_client=32 max_inflight_total=120
```

`GOMEMLIMIT` is set by `scripts/entrypoint-supervisord.sh`; the boot log
does not print it, so check it with the `/proc` command in §3.

---

## 5. Mitigate

### Block an address at the edge (stops it before it reaches riff)

Add a matcher to the Caddyfile in use and redeploy. This is the right
response to a single-address flood: it costs the instance nothing.

### Lower a bound (no redeploy of code — env only)

Set in `fly.toml`'s `[env]`, then `fly deploy`:

| Variable | Default | Effect |
| --- | --- | --- |
| `RIFF_GUARD_MAX_BODY_BYTES` | `1048576` (1 MiB) | JSON body ceiling |
| `RIFF_GUARD_MAX_UPLOAD_BYTES` | `41943040` (40 MiB) | Upload body ceiling |
| `RIFF_GUARD_MAX_INFLIGHT_CLIENT` | `32` | Concurrent requests per address |
| `RIFF_GUARD_MAX_INFLIGHT_TOTAL` | `120` | Concurrent requests, all addresses |
| `RIFF_GUARD_READ_HEADER_TIMEOUT` | `10` (s) | Slowloris window |
| `RIFF_GUARD_IDLE_TIMEOUT` | `120` (s) | Idle keep-alive window |
| `GOMEMLIMIT` | 75% of the cgroup | Go heap soft ceiling |

**Raise a bound only with a reason.** A ceiling that is raised "to stop
the errors" is a ceiling that no longer protects the machine, and the
next incident will be worse.

### Enable the rate limiters too

The guard bounds *how much* a caller may hold; the limiters bound *how
often* it may ask. They are complementary and both are opt-in:

```toml
[env]
  RIFF_RATE_LIMIT = "1"
  RIFF_FRAMEWORK_RATE_LIMIT = "1"
  RIFF_TRUSTED_PROXIES = "private"   # caddy is on the same host
```

`RIFF_TRUSTED_PROXIES` is **load-bearing**. Without it the limiters key
on caddy's loopback address, so every visitor shares one bucket and the
per-IP budgets silently become instance-wide — which is why the limiter
was left off originally. The default is already `private`, so this is
usually correct as written; set it explicitly so a future edit cannot
break it unnoticed.

---

## 6. Post-incident: what to capture

Before the log window rotates, save this — it is the only record:

```bash
mkdir -p incident-$(date -u +%Y%m%dT%H%M%SZ)
cd incident-*

fly logs -a ravine > all.log
grep 'guard:' all.log > guard.log
grep 'guard: offender' all.log > offenders.log
fly status -a ravine > status.txt
fly machine list -a ravine > machines.txt
fly ssh console -a ravine -C 'dmesg -T' > dmesg.txt 2>&1
```

The useful questions afterwards:

1. **Which bound fired first?** The first `guard: refused` in the window
   is the vector; everything after is a consequence.
2. **Was the guard installed?** (`guard: resource bounds are in force`)
3. **Was `GOMEMLIMIT` set?** (§3)
4. **Which path?** `top_path` on the offender line names what they were
   after, which tells you whether a specific handler is the amplifier.
5. **Did the instance recover on its own?** If Fly restarted it, the
   bounds held; if it stayed down, something saturated the machine
   before a bound could refuse.

---

## 7. Known amplification surfaces (what was hardened, and why)

Recorded so a future incident can be matched against a known vector
rather than re-derived. Each of these is fixed in the tree; the list is
what the fixes were for.

| Surface | Vector | Fix |
| --- | --- | --- |
| `internal/pattoken` | Every PAT-bearing request scanned the whole table with a bcrypt compare per row (~50-100 ms each) on a single shared CPU. A few requests per second pins the core; every other request queues behind it. A bogus `memos_pat_*` value cost the same. | Verified **and rejected** tokens are cached (60 s / 30 s TTL), so a repeat costs a map lookup. `last_used_at` is throttled to one write per minute — it was a DB write on every authenticated request. |
| `pb/connect/memo_export.go` | The archive is built in memory and returned as one `HttpBody`. A comment claimed a 256 MiB cap; **nothing enforced it**. A user with large attachments could allocate the whole cgroup from their own data. | The ZIP writer is wrapped in a hard ceiling (the import cap), enforced as the archive is built rather than after. |
| `pb/api` REST handlers (8 sites) | `io.ReadAll(e.Request.Body)`, bounded only by PocketBase's 32 MiB global `BodyLimit`. N concurrent × 32 MiB is an OOM. | All read through `guard.ReadBody`, which refuses a declared oversize body before reading a byte. |
| `pb/api/file_thumbnail.go` | A thumbnail decode is hundreds of megabytes, and a feed of images pointing at the same uncached attachment decoded it once per concurrent request. | Single-flighted, so a stampede costs one decode. |
| `pb/api/file_routes.go` (`?motion=true`) | Any caller could add the query parameter to any attachment they may read and make the server buffer the whole blob per request. | Read under a 16 MiB ceiling, matching the upload-time detection limit. |
| `pb/api/*_sse.go` | An SSE stream is a *standing* allocation. The V0 handler had **no auth check at all**, so an anonymous caller could open unbounded streams. | Both handlers require an identity and share a per-address + global stream-slot bound. |
| `pb/flarum/api/context.go` | `json.NewDecoder(e.Request.Body)` into a `map[string]any` — a JSON document expands several times its wire size when parsed. | Decoder wrapped in a 4 MiB ceiling. |
| `http.Server` | PocketBase sets read timeouts but **no `IdleTimeout`**, so an idle keep-alive connection held a goroutine and its buffers forever. | `IdleTimeout` set from the guard. |
| Go runtime | No `GOMEMLIMIT`, so the collector had no idea it was in a 256 MB cgroup and the kernel killed it. | Set to 75% of the cgroup limit by the entrypoint. |

### The two that are NOT fixed by a bound

- **A rate limiter is not a memory bound.** Both of riff's limiters key
  on a client address and cap arrival rate; neither caps how much a
  caller may hold at once. The guard is the other half.
- **A bound that must be enabled is off when needed.** Both rate
  limiters are opt-in and were off in production. The guard is
  deliberately always on, which is the reason it exists as a separate
  package rather than another knob.
