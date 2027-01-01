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
	for _, text := range []string{"true", "127.0.0.1", "10.0.0.0/8,"} {
		if _, err := New(text); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
}
