# wyzectl

wyzectl reads and sets the night vision mode (auto, on or off) of Wyze
cameras from the command line. It talks to the cameras on your network and
uses [go2rtc](https://github.com/AlexxIT/go2rtc) as a library for the Wyze
cloud client and the TUTK camera protocol.

## Supported cameras

| Model     | Camera                 | Path                                       |
|-----------|------------------------|--------------------------------------------|
| `HL_CAM4` | Wyze Cam v4            | TUTK, straight to the camera               |
| `GW_DUO`  | Wyze Cam Pan Duo       | the gwell-proxy control socket             |

Only these two models are tested. `--all` picks `HL_CAM4` cameras from the
account and two-lens cameras from the control socket. A camera named on the
command line is tried over TUTK whatever its model, as long as the Wyze cloud
lists it with a TUTK address and its firmware uses DTLS; if not, wyzectl
reports it as unsupported (exit 3). A name that is neither on the account nor
listed by the control socket is reported as `unreachable: no camera with that
name` (exit 1).

## Requirements

- A running [docker-wyze-bridge](https://github.com/IDisposable/docker-wyze-bridge) (the Go version)
  and its state folder. wyzectl reads the bridge's saved Wyze login from
  `wyze-bridge.state.json` in that folder. It never logs in, never refreshes
  the login and never writes the file. If the saved login expires within five
  minutes, wyzectl stops and lets the bridge refresh it first.
- For two-lens cameras: a gwell-proxy build that creates the control socket
  `gwell-control.sock` in the same state folder. Not every bridge build has
  it. Without the socket, a named two-lens camera is reported as unreachable
  (exit 1), and `--all` leaves two-lens cameras out and says so on stderr.
  The socket's protocol (one JSON request line and one JSON reply line per
  connection) is described at the top of `gwell.go`.
- The machine running wyzectl must reach the cameras over UDP.

## Build

Go 1.26 or later.

```sh
go build .
```

This gives the `wyzectl` binary. While the night vision additions to go2rtc
are not released, `go.mod` replaces `github.com/AlexxIT/go2rtc` with a pinned
commit of the fork [jaxzin/go2rtc](https://github.com/jaxzin/go2rtc) (branch
`feature/wyze-night-vision`, cut from v1.10.0).

## Usage

```text
wyzectl [--json] [--state DIR] nv get <camera>... | --all [--match PATTERN] [--lens pan|fixed|both]
wyzectl [--json] [--state DIR] nv set <camera>... | --all [--match PATTERN] auto|on|off [--lens pan|fixed|both]
```

- `--state DIR`: the bridge's state folder. Default `state`.
- `<camera>`: a Wyze nickname, compared case-insensitively, or the bridge's
  stream name for it (`Garden Cam` or `garden_cam`). Give several to act on
  several cameras; repeats are dropped.
- `--all`: every camera named in `DIR/wyzectl-cameras.txt`, one per line in
  file order (blank lines and lines starting with `#` are ignored). Without
  that file, `--all` selects every `HL_CAM4` camera on the Wyze account that
  has a nickname, by that nickname, and every two-lens camera the control
  socket lists, by the stream name the socket gives (for example
  `roof_duo`), sorted by name. If the control socket is not reachable,
  `--all` selects the account cameras only and says on stderr that two-lens
  cameras were left out.
- `--match PATTERN`: narrows `--all` with a shell-style glob (`*`, `?`,
  `[...]`). A camera matches if the glob matches its whole name,
  case-insensitively, or if the glob, turned into a stream name the way a
  nickname is (spaces become `_`, other punctuation is dropped, glob
  characters are kept), matches the camera's stream name. For example,
  `--match '*Yard Cam'` selects both a camera nicknamed `Back Yard Cam` and a
  two-lens camera the socket lists as `front_yard_cam`.
- `--lens pan|fixed|both`: which lens of a two-lens camera to read or set.
  Default `both`. `pan` and `fixed` need every selected camera to have two
  lenses.
- `--json`: print one JSON object per camera instead of a line of text.

All selected cameras are handled at the same time. Results are printed in
selection order, each under the name the camera was given or selected by.

### Examples

```sh
# Read one camera.
wyzectl --state /path/to/state nv get 'Garden Cam'
# Garden Cam: auto (port 60437 via cache)

# Turn night vision on for two cameras.
wyzectl --state /path/to/state nv set 'Garden Cam' 'Porch Cam' on

# Set only the pan lens of a two-lens camera to off.
wyzectl --state /path/to/state nv set 'Roof Duo' off --lens pan

# Read every camera, as JSON.
wyzectl --json --state /path/to/state nv get --all
# {"cam":"Garden Cam","mode":"auto","port":60437,"via":"cache"}
# {"cam":"Porch Cam","mode":"on","port":41000,"via":"lookup"}
# {"cam":"roof_duo","mode":"mixed","via":"gwell","pan":"auto","fixed":"on"}

# Set every camera whose name ends in "cam" to auto.
wyzectl --state /path/to/state nv set --all --match '*cam' auto
```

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

wyzectl first works out which cameras are two-lens: those the control socket
lists.

- **Two-lens cameras (`GW_DUO`)** do not speak TUTK. gwell-proxy already
  holds a session to each of them, so wyzectl sends one JSON request per
  camera over the control socket and gwell-proxy reads or sets the night
  vision on that session.
- **Every other camera** is spoken to directly over TUTK, with go2rtc's Wyze
  client (commands K10040 to read and K10042 to set; a set is confirmed by a
  read). wyzectl asks the Wyze cloud for the account's camera list once per
  run, with the bridge's saved login, to get each camera's address and keys.
  It then finds the camera's TUTK session port in this order: the port cached
  in `DIR/tutkports.json`, the TUTK cloud lookup (about 0.1 s), and a sweep of
  the camera's UDP ports on the LAN (about 50 s). A port that works is cached.
  If all three fail, the cached port (or, with none cached, the port the
  lookup gave) is tried one more time: a camera that has had about five
  sessions in quick succession answers nothing for a while, and answers again
  by the time the sweep is over. Such a run takes about a minute.

wyzectl never prints the access token, a camera's address, UID, MAC or keys.

## License

MIT. See [LICENSE](LICENSE).
