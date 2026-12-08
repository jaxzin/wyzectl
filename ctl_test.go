package main

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeCtl: the camera answers only on livePort; records which ports were tried.
func fakeCtl(t *testing.T, livePort, lookupGives, sweepGives int) (*Ctl, *[]string) {
	var log []string
	var mu sync.Mutex // the main loop runs cameras in parallel
	add := func(s string) { mu.Lock(); log = append(log, s); mu.Unlock() }
	c := &Ctl{cachePath: filepath.Join(t.TempDir(), "tutkports.json")}
	c.urlFor = func(cam string) (*url.URL, error) {
		if cam == "Shed Duo" { // a two-lens camera is not in the account list
			return nil, errNotListed
		}
		return url.Parse("wyze://192.0.2.1?uid=X")
	}
	c.tryPort = func(_ *url.URL, port int, mode string, _ time.Duration) (string, error) {
		add(fmt.Sprint("try ", port))
		if port != livePort {
			return "", errors.New("no answer")
		}
		if mode == "" {
			return "auto", nil
		}
		return mode, nil
	}
	c.lookupPort = func(*url.URL) (int, error) {
		add("lookup")
		if lookupGives == 0 {
			return 0, errors.New("lookup down")
		}
		return lookupGives, nil
	}
	c.sweepPort = func(*url.URL) (int, error) {
		add("sweep")
		return sweepGives, nil
	}
	return c, &log
}

func TestCacheHitSkipsLookup(t *testing.T) {
	c, log := fakeCtl(t, 60437, 60437, 60437)
	c.save("garden cam", 60437)
	r := c.Do("Garden Cam", "on")
	if r.Via != "cache" || r.Mode != "on" || r.code != exitOK || len(*log) != 1 {
		t.Fatalf("%+v %v", r, *log)
	}
}

func TestStaleCacheFallsToLookupAndRecaches(t *testing.T) {
	c, log := fakeCtl(t, 41000, 41000, 0)
	c.save("garden cam", 60437)
	r := c.Do("Garden Cam", "")
	if r.Via != "lookup" || r.Port != 41000 || r.Mode != "auto" {
		t.Fatalf("%+v %v", r, *log)
	}
	if c.load("garden cam") != 41000 {
		t.Fatal("not re-cached")
	}
}

func TestLookupDownFallsToSweep(t *testing.T) {
	c, log := fakeCtl(t, 35195, 0, 35195)
	r := c.Do("Porch Cam", "off")
	if r.Via != "sweep" || r.Port != 35195 || fmt.Sprint(*log) != "[lookup sweep try 35195]" {
		t.Fatalf("%+v %v", r, *log)
	}
}

func TestSamePortNotTriedTwice(t *testing.T) {
	c, log := fakeCtl(t, 1, 60437, 60437) // camera never answers
	c.save("garden cam", 60437)
	r := c.Do("Garden Cam", "on")
	if r.code != exitFailed || fmt.Sprint(*log) != "[try 60437 lookup sweep]" {
		t.Fatalf("%+v %v", r, *log)
	}
}

func TestUnsupportedAndWorst(t *testing.T) {
	c, _ := fakeCtl(t, 60437, 60437, 60437)
	duo := c.Do("Shed Duo", "auto")
	if duo.code != exitUnsupported {
		t.Fatalf("%+v", duo)
	}
	ok := Result{code: exitOK}
	if worst([]Result{ok, duo}) != exitUnsupported || worst([]Result{duo, {code: exitFailed}, ok}) != exitFailed ||
		worst([]Result{ok}) != exitOK {
		t.Fatal("worst")
	}
}
