package main

import (
	"context"
	"errors"
	"testing"
)

func TestPanelBindDefaultsAndLANRequireTLS(t *testing.T) {
	tests := []struct {
		listen, origin, cert, key, want string
		demo                            bool
	}{
		{listen: "127.0.0.1:8090", want: "http://127.0.0.1:8090"},
		{listen: "0.0.0.0:8090"},
		{listen: "0.0.0.0:8443", cert: "cert", key: "key"},
		{listen: "0.0.0.0:8443", origin: "https://tecnomail.lan:8443", cert: "cert", key: "key", want: "https://tecnomail.lan:8443"},
		{listen: "0.0.0.0:8443", origin: "https://tecnomail.lan:8443", cert: "cert", key: "key", demo: true},
		{listen: "127.0.0.1:8443", cert: "cert", key: "key", want: "https://127.0.0.1:8443"},
		{listen: "0.0.0.0:8443", cert: "cert", key: "key", origin: "https://tecnomail.lan:8443/settings"},
	}
	for _, tc := range tests {
		u, err := panelURL(tc.listen, tc.origin, tc.cert, tc.key, tc.demo)
		if tc.want == "" && err == nil || tc.want != "" && (err != nil || u.String() != tc.want) {
			t.Errorf("listen=%s origin=%s -> %v %v, want %s", tc.listen, tc.origin, u, err, tc.want)
		}
	}
}

type fakeInstaller struct {
	version              string
	checkErr, installErr error
}

func (f fakeInstaller) Check(context.Context) (string, error) { return f.version, f.checkErr }
func (f fakeInstaller) Install(context.Context) error         { return f.installErr }

func TestStartupUpdateNeverBlocksTheCurrentVersion(t *testing.T) {
	broken := errors.New("offline")
	for name, tc := range map[string]struct {
		in   fakeInstaller
		want bool
	}{
		"current":        {fakeInstaller{}, false},
		"check failed":   {fakeInstaller{checkErr: broken}, false},
		"install failed": {fakeInstaller{version: "2.0.0", installErr: broken}, false},
		"installed":      {fakeInstaller{version: "2.0.0"}, true},
	} {
		if got := installAtStartup(tc.in); got != tc.want {
			t.Errorf("%s: restart=%v", name, got)
		}
	}
	if err := run([]string{"-version"}); err != nil {
		t.Fatal(err)
	}
}
