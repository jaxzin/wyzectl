package main

// The Wyze account side: the saved login written by docker-wyze-bridge, the
// account's camera list from the Wyze cloud, and the TUTK address of one
// camera. None of the values read here are ever printed.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/wyze"
)

// stateFile, in the state dir, holds the bridge's saved login.
const stateFile = "wyze-bridge.state.json"

// expiryMargin: a saved login closer than this to its expiry is not used. The
// bridge refreshes it; wyzectl never does.
const expiryMargin = 5 * time.Minute

var (
	errNoLogin       = errors.New("no saved login in the state dir")
	errLoginExpiring = errors.New("saved login is about to expire")
)

// savedLogin is the part of the bridge's saved login that wyzectl uses.
type savedLogin struct {
	AccessToken string
	PhoneID     string
}

// loadLogin reads the saved login from DIR/wyze-bridge.state.json. A missing
// or unreadable file, a missing access token, phone ID or expiry time, or an
// expiry time that does not parse, all count as no saved login.
func loadLogin(state string, now time.Time) (savedLogin, error) {
	b, err := os.ReadFile(filepath.Join(state, stateFile))
	if err != nil {
		return savedLogin{}, errNoLogin
	}
	var f struct {
		Auth struct {
			AccessToken string `json:"access_token"`
			PhoneID     string `json:"phone_id"`
			ExpiresAt   string `json:"expires_at"`
		} `json:"auth"`
	}
	if json.Unmarshal(b, &f) != nil {
		return savedLogin{}, errNoLogin
	}
	a := f.Auth
	if a.AccessToken == "" || a.PhoneID == "" {
		return savedLogin{}, errNoLogin
	}
	exp, err := time.Parse(time.RFC3339, a.ExpiresAt)
	if err != nil {
		return savedLogin{}, errNoLogin
	}
	if exp.Sub(now) < expiryMargin {
		return savedLogin{}, errLoginExpiring
	}
	return savedLogin{AccessToken: a.AccessToken, PhoneID: a.PhoneID}, nil
}

// fetchCameras asks the Wyze cloud for the account's cameras with go2rtc's
// client. The list holds only cameras with a LAN address (TUTK cameras).
func fetchCameras(l savedLogin) ([]*wyze.Camera, error) {
	c := wyze.NewCloud("", "")
	c.SetAuth(l.AccessToken, l.PhoneID)
	return c.GetCameraList()
}

// lister returns the account's TUTK cameras; a seam for tests.
type lister func() ([]*wyze.Camera, error)

// accountLister reads the saved login and fetches the camera list, at most
// once however often and from however many goroutines it is called.
func accountLister(login func() (savedLogin, error), fetch func(savedLogin) ([]*wyze.Camera, error)) lister {
	return once(func() ([]*wyze.Camera, error) {
		l, err := login()
		if err != nil {
			return nil, err
		}
		return fetch(l)
	})
}

// once wraps f so that it runs at most once; every call gets its result.
func once[T any](f func() (T, error)) func() (T, error) {
	var o sync.Once
	var v T
	var err error
	return func() (T, error) {
		o.Do(func() { v, err = f() })
		return v, err
	}
}

// findCamera returns the camera a name stands for: its nickname, compared
// case-insensitively, or its stream name (see streamName). A blank name stands
// for no camera.
func findCamera(cams []*wyze.Camera, name string) *wyze.Camera {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	key := streamName(name)
	for _, c := range cams {
		if strings.EqualFold(c.Nickname, name) || (key != "" && streamName(c.Nickname) == key) {
			return c
		}
	}
	return nil
}

// tutkURL builds the wyze:// address go2rtc's TUTK client dials, the same way
// go2rtc does for its own wyze streams. The address holds the camera's keys
// and is never printed.
func tutkURL(c *wyze.Camera) (*url.URL, error) {
	if c.IP == "" || c.P2PID == "" || c.ENR == "" {
		return nil, fmt.Errorf("%w: no TUTK address (%s)", errUnsupported, c.ProductModel)
	}
	if c.DTLS != 1 {
		return nil, fmt.Errorf("%w: no DTLS (%s)", errUnsupported, c.ProductModel)
	}
	q := url.Values{}
	q.Set("uid", c.P2PID)
	q.Set("enr", c.ENR)
	q.Set("mac", c.MAC)
	q.Set("model", c.ProductModel)
	q.Set("dtls", "true")
	return &url.URL{Scheme: "wyze", Host: c.IP, RawQuery: q.Encode()}, nil
}

// errNotListed is the answer for a name that is not in the account's TUTK
// camera list, and so is in neither list wyzectl knows (a two-lens camera
// the control socket lists never gets here). It is a failure (exit 1), not
// "unsupported", so a mistyped name does not look like an unsupported model.
// The cloud leaves out cameras without a LAN address, so this also covers a
// two-lens camera the control socket does not list.
var errNotListed = errors.New("unreachable: no camera with that name")

// accountURL returns the TUTK address of the camera called name, reading the
// account's camera list through list.
func accountURL(list lister, name string) (*url.URL, error) {
	cams, err := list()
	if err != nil {
		return nil, errors.New("cannot read the camera list: " + err.Error())
	}
	c := findCamera(cams, name)
	if c == nil {
		return nil, errNotListed
	}
	return tutkURL(c)
}
