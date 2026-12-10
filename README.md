# wyzectl

wyzectl is a command-line tool that reads and changes settings on Wyze
cameras from your own network. It is for people who run their cameras through
[docker-wyze-bridge](https://github.com/IDisposable/docker-wyze-bridge) and
want to script what the Wyze app does by hand.

Each setting is a command. The commands so far:

| Command | Setting                         |
|---------|---------------------------------|
| `nv`    | Night vision: auto, on or off   |

Every command selects cameras the same way, prints the same kind of result
and uses the same exit codes, so a new setting is one more command and does
not change the rest.

```sh
wyzectl --state /path/to/state nv set 'Garden Cam' on
# Garden Cam: on (port 60437 via cache)
```

## Supported cameras

| Model     | Camera           | How wyzectl reaches it                                 |
|-----------|------------------|--------------------------------------------------------|
| `HL_CAM4` | Wyze Cam v4      | TUTK, straight to the camera on the LAN                |
| `GW_DUO`  | Wyze Duo Cam Pan | Through gwell-proxy, a part of docker-wyze-bridge      |

Only these two models are tested. A camera named on the command line is
tried over TUTK whatever its model, as long as the Wyze cloud lists it with a
TUTK address and its firmware uses DTLS; if not, wyzectl reports it as
unsupported (exit 3).

## How wyzectl relates to docker-wyze-bridge

wyzectl is a client that runs next to the bridge. It uses two things the
bridge has:

- **The saved Wyze login.** wyzectl reads it from the bridge's state folder
  and asks the Wyze cloud for the account's camera list. It never logs in,
  never refreshes the login and never writes the file.
- **The Duo sessions.** A Duo takes settings only through Wyze's Gwell
  server, and that server answers settings traffic only on the newest session
  of the account. gwell-proxy holds the Duo sessions for video, so a second
  program that opened its own session would fight with it. wyzectl asks
  gwell-proxy to do the work over a local socket.

A v4 camera is spoken to directly; the bridge is not in that path.

## Requirements

- **A docker-wyze-bridge state folder** (the Go version of the bridge) that
  holds `wyze-bridge.state.json`. If the saved login expires within five
  minutes, wyzectl stops and lets the bridge refresh it first.
- **For Duo cameras: gwell-proxy with the control socket.** Build it from the
  branch `feature/camera-control` of
  [jaxzin/docker-wyze-bridge](https://github.com/jaxzin/docker-wyze-bridge/tree/feature/camera-control).
  The change is proposed upstream in
  [IDisposable/docker-wyze-bridge#195](https://github.com/IDisposable/docker-wyze-bridge/pull/195);
  upstream builds do not have the socket. gwell-proxy creates
  `gwell-control.sock` in the state folder. Without the socket, a named Duo
  is reported as unreachable (exit 1), and `--all` leaves Duos out and says
  so on stderr. The socket's protocol (one JSON request line and one JSON
  reply line per connection) is described at the top of `gwell.go`.
- **Network:** the machine running wyzectl must reach the cameras over UDP,
  and the internet for the Wyze cloud's camera list.

## Build

Go 1.26 or later.

```sh
go build .
```

This gives the `wyzectl` binary. `go.mod` replaces `github.com/AlexxIT/go2rtc`
with a pinned commit of the fork
[jaxzin/go2rtc](https://github.com/jaxzin/go2rtc) (branch
`feature/wyze-night-vision`), which adds the library code wyzectl needs. The
additions are proposed upstream in
[AlexxIT/go2rtc#2841](https://github.com/AlexxIT/go2rtc/pull/2841).

## Usage

```text
wyzectl [--json] [--state DIR] <command> <action> <cameras> [value] [options]
```

Options for every command, given before the command:

- `--state DIR`: the bridge's state folder. Default `state`.
- `--json`: print one JSON object per camera instead of a line of text.

### Selecting cameras

Give one or more cameras, or `--all`. Not both.

- `<camera>`: a Wyze nickname, compared case-insensitively, or the bridge's
  stream name for it (`Garden Cam` or `garden_cam`). Repeats are dropped.
- `--all`: every camera named in `DIR/wyzectl-cameras.txt`, one per line in
  file order (blank lines and lines starting with `#` are ignored). Without
  that file, `--all` selects every `HL_CAM4` camera on the Wyze account that
  has a nickname, by that nickname, and every camera the control socket
  lists, by the stream name the socket gives (for example `roof_duo`), sorted
  by name. If the control socket is not reachable, `--all` selects the
  account cameras only and says on stderr that Duos were left out.
- `--match PATTERN`: narrows `--all` with a shell-style glob (`*`, `?`,
  `[...]`). A camera matches if the glob matches its whole name,
  case-insensitively, or if the glob, turned into a stream name the way a
  nickname is (spaces become `_`, other punctuation is dropped, glob
  characters are kept), matches the camera's stream name. For example,
  `--match '*Yard Cam'` selects both a camera nicknamed `Back Yard Cam` and a
  Duo the socket lists as `front_yard_cam`.
- `--lens pan|fixed|both`: which lens of a two-lens camera to act on. Default
  `both`. `pan` and `fixed` need every selected camera to have two lenses.

All selected cameras are handled at the same time. Results are printed in
selection order, each under the name the camera was given or selected by.

### nv: night vision

```text
wyzectl [--json] [--state DIR] nv get <camera>... | --all [--match PATTERN] [--lens pan|fixed|both]
wyzectl [--json] [--state DIR] nv set <camera>... | --all [--match PATTERN] auto|on|off [--lens pan|fixed|both]
```

`get` reads the mode. `set` changes it and confirms the change by reading it
back. For `set`, the last word is the mode, so a camera cannot be named
`auto`, `on` or `off` on the command line.

```sh
# Read one camera.
wyzectl --state /path/to/state nv get 'Garden Cam'
# Garden Cam: auto (port 60437 via cache)

# Turn night vision on for two cameras.
wyzectl --state /path/to/state nv set 'Garden Cam' 'Porch Cam' on

# Set only the pan lens of a Duo to off.
wyzectl --state /path/to/state nv set 'Roof Duo' off --lens pan

# Read every camera, as JSON.
wyzectl --json --state /path/to/state nv get --all
# {"cam":"Garden Cam","mode":"auto","port":60437,"via":"cache"}
# {"cam":"Porch Cam","mode":"on","port":41000,"via":"lookup"}
# {"cam":"roof_duo","mode":"mixed","via":"gwell","pan":"auto","fixed":"on"}

# Set every camera whose name ends in "cam" to auto.
wyzectl --state /path/to/state nv set --all --match '*cam' auto
```

A Duo's `mode` is the lenses' mode when they agree, else `mixed`.

## Exit codes

| Code | Meaning                                                              |
|------|----------------------------------------------------------------------|
| 0    | Every camera answered.                                               |
| 1    | A camera was unreachable or refused, a name is neither on the account nor listed by the control socket, or the camera list or saved login could not be read. |
| 2    | Usage error, or `--all` selected no camera, or `--lens pan` or `--lens fixed` with a single-lens camera. |
| 3    | A camera is unsupported: it is on the account, but has no TUTK address or its firmware does not use DTLS. |

With several cameras the worst result wins: 1 if any failed, else 3 if any
was unsupported, else 0. On exit 2, and when the camera list cannot be read
for `--all`, no camera is touched.

## How it works

wyzectl first works out which cameras are Duos: those the control socket
lists.

- **Duo cameras (`GW_DUO`)**: wyzectl sends one JSON request per camera over
  the control socket, and gwell-proxy reads or sets the value on a Gwell
  session.
- **Every other camera** is spoken to directly over TUTK, with
  [go2rtc](https://github.com/AlexxIT/go2rtc)'s Wyze client used as a
  library. wyzectl asks the Wyze cloud for the account's camera list once per
  run to get each camera's address and keys. It then finds the camera's TUTK
  session port in this order: the port cached in `DIR/tutkports.json`, the
  TUTK cloud lookup (about 0.1 s), and a sweep of the camera's UDP ports on
  the LAN (about 50 s). A port that works is cached. If all three fail, the
  cached port (or, with none cached, the port the lookup gave) is tried one
  more time: a camera that has had about five sessions in quick succession
  answers nothing for a while, and answers again by the time the sweep is
  over. Such a run takes about a minute.

wyzectl never prints the access token, a camera's address, UID, MAC or keys.

## Where a new setting goes

| Part | File |
|---|---|
| Command line, camera selection, output, exit codes | `main.go` |
| TUTK cameras: port finding and the request itself | `ctl.go` |
| Duo cameras: the control socket client | `gwell.go` |
| Saved login and the account's camera list | `account.go` |

A setting for a TUTK camera needs its command in go2rtc's Wyze client. A
setting for a Duo needs an operation on gwell-proxy's control socket.

## License

MIT. See [LICENSE](LICENSE).
