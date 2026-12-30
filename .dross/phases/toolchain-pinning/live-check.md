# Live check: real downloads on helicon

## Repeated before shipping, 2026-12-30

Run again because t-25..t-30 changed the install scripts after the run below. Code:
`19b99de4`. Workdir: `/var/lib/buildcache/src/dross-live-ship-1230d`, by itself, with the
host lock free.

Result: PASS in 48s. 5 installed, 0 refused, 0 failed; the same versions and sizes as
below. Nothing was left on the host.

| Step | Took |
|---|---|
| dry run | 1.0s |
| `bootstrap --apply` | 21.4s |
| the lane | 0.9s |
| second `--apply` (0 installed) | 0.4s |
| `clean --apply` | 0.8s |
| `bootstrap --apply` again | 21.1s |
| `clean --all --apply` | 1.0s |

Three runs before it the same morning did not pass, none because of dross's scripts:

- FAIL: `~/.bashrc.bak-20260912` went from the host during the run. Another session was
  deleting old backup files on helicon in the same second.
- Timed out after 9 minutes, waiting for the host lock that a barktime run held.
- FAIL: a `dross test` started beside it registered itself in the neighbouring `dross`
  workdir, which the test compares. It needs a host where nothing else changes.

## First run, 2026-12-27

Run on 2026-12-27 against helicon (Fedora Linux 44, x86_64, 13 cores), in a scratch
workdir that did not exist: `/var/lib/buildcache/src/dross-live-t22`. Code: `8ce9e320`
plus the test itself.

```
DROSS_LIVE_HOST=helicon DROSS_LIVE_WORKDIR=/var/lib/buildcache/src/dross-live-t22 \
  go test -count=1 -v -timeout 2h -run 'TestLiveToolchain$' ./internal/cmd
```

Result: PASS in 62s.

Run again after review tightened two of the test's safety checks: PASS in 62s, each step
within 0.3s of the timings below.

It was run by an agent in `--solo`, not attended. The user cleared the task's
precondition for that.

## Versions and sizes

| Installed | Pinned by | Host's own | Size |
|---|---|---|---|
| go 1.27.5 | go.mod | 1.26.12 | 277M |
| node 22.23.5 | .nvmrc | 24.22.3 | 199M |
| dotnet 9.0.320 | global.json | none | 576M |
| staticcheck 0.8.2 | dross | none | 17M (`bin`) |
| markdownlint 0.50.1 | dross | none | 18M (`npm`) |

1.1G in all. A lane on the host ran each program, and each printed the version above.

## Timings

| Step | Took |
|---|---|
| dry run | 2.7s |
| `bootstrap --apply` | 24.8s |
| the lane | 2.5s |
| second `--apply` (0 installed) | 1.6s |
| `clean --apply` | 1.3s |
| `bootstrap --apply` again | 24.7s |
| `clean --all --apply` | 1.7s |

## Left as it was

Compared before and after, by name: the login PATH, where a login shell finds each
program, the go and node versions, HOME and the directories in it an install could write
to (`go`, `.local`, `.config`, `.cache`, `.npm` and others, one level deep). Also the
directory beside the workdir, `.dross-cache`, and the granted `dross` workdir's runs.
The granted workdir had no toolchain directory, so its listing was compared as absent.

Given the granted workdir itself, the test refuses: "is there already".

## Earlier runs

- The first dry run called Fedora's go, `go1.26.12-X:nodwarf5`, unreadable. Fixed in t-24.
- The first `--apply` was refused because another project held the host lock. The test now waits.
- Two runs installed correctly and failed on mistakes in the test: it made a workdir that
  bootstrap had made, and it looked for a word that is in every report. What the first
  of them left (the scratch workdir and its toolchain) was removed by hand.
