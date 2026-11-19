package main

import "testing"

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
