package netguard

import (
	"net/netip"
	"testing"
)

func TestAllows(t *testing.T) {
	local, err := New("127.0.0.0/8, fd00::/8")
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]struct{ normal, withExceptions bool }{
		"8.8.8.8":                {true, true},
		"172.32.0.1":             {true, true},
		"2606:4700::1111":        {true, true},
		"127.0.0.1":              {false, true},
		"::ffff:127.0.0.1":       {false, true},
		"fd00::1":                {false, true},
		"fd00::1%en0":            {false, true},
		"192.0.0.1":              {false, false},
		"192.0.2.1":              {false, false},
		"192.88.99.1":            {false, false},
		"198.18.0.1":             {false, false},
		"198.19.255.255":         {false, false},
		"198.51.100.1":           {false, false},
		"203.0.113.1":            {false, false},
		"2001:db8::1":            {false, false},
		"3fff::1":                {false, false},
		"10.1.2.3":               {false, false},
		"::ffff:10.1.2.3":        {false, false},
		"172.31.255.255":         {false, false},
		"192.168.0.1":            {false, false},
		"169.254.169.254":        {false, false},
		"100.64.0.1":             {false, false},
		"0.0.0.0":                {false, false},
		"255.255.255.255":        {false, false},
		"224.0.0.1":              {false, false},
		"::":                     {false, false},
		"::1":                    {false, false},
		"fe80::1%en0":            {false, false},
		"ff02::1":                {false, false},
		"64:ff9b::a00:1":         {false, false},
		"2002:a00:1::":           {false, false},
		"2001:0:4136:e378::f5ff": {false, false},
	} {
		a := netip.MustParseAddr(addr)
		if got := (Guard{}).Allows(a); got != want.normal {
			t.Errorf("%s: allowed is %v, want %v", addr, got, want.normal)
		}
		if got := local.Allows(a); got != want.withExceptions {
			t.Errorf("%s with exceptions: allowed is %v, want %v", addr, got, want.withExceptions)
		}
	}
}

func TestBadExceptionIsRejected(t *testing.T) {
	for _, text := range []string{"true", "127.0.0.1", "10.0.0.0/8,", "10.1.2.3/8", "::ffff:10.0.0.0/104"} {
		if _, err := New(text); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
}

func TestControl(t *testing.T) {
	for address, want := range map[string]error{
		"8.8.8.8:443":                 nil,
		"[2606:4700::1111]:443":       nil,
		"127.0.0.1:80":                ErrBlocked,
		"[::ffff:169.254.169.254]:80": ErrBlocked,
		"example.com:80":              ErrBlocked,
		"/var/run/docker.sock":        ErrBlocked,
		"":                            ErrBlocked,
	} {
		if got := (Guard{}).Control("tcp", address, nil); got != want {
			t.Errorf("%q: got %v, want %v", address, got, want)
		}
	}
}
