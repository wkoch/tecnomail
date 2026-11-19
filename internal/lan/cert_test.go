package lan

import (
	"crypto/x509"
	"net"
	"testing"
	"time"
)

func TestCertificateTrustAndPrivateIPConstraints(t *testing.T) {
	now := time.Now()
	root, key, err := createAuthority(now)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(root) || len(fingerprint(root)) != 64 {
		t.Fatal("invalid CA export")
	}
	for _, address := range []string{"192.168.40.10", "10.20.30.40"} {
		leaf, err := issue(root, key, net.ParseIP(address), now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: address, CurrentTime: now}); err != nil {
			t.Fatal(err)
		}
		if leaf.Leaf.VerifyHostname("example.org") == nil || leaf.Leaf.VerifyHostname("192.168.40.20") == nil {
			t.Fatal("certificate also accepted an unconfigured address")
		}
	}
	if _, err := issue(root, key, net.ParseIP("8.8.8.8"), now); err == nil {
		t.Fatal("private authority issued an unrestricted public IP certificate")
	}
}
