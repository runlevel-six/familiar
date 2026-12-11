// SPDX-License-Identifier: Apache-2.0

package denylist

import (
	"fmt"
	"os"
	"testing"
)

func TestDenylistMatching(t *testing.T) {
	f := t.TempDir() + "/denylist"
	_ = os.WriteFile(f, []byte("# site terms\nquux\nexample.org\n\nSecretHost\n"), 0o600)
	d := Load(f)
	if !d.Configured || !d.OK || len(d.Terms) != 3 {
		t.Fatalf("%+v", d)
	}
	got := d.Hits("A quuxify design.\nUses Quux for media.\nSee docs.example.org/x and secrethost_v2.\nmy-example.org-thing is fine?")
	want := []Hit{{"quux", 2}, {"example.org", 3}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("hits %v, want %v (whole words only, case-insensitive; secrethost_v2 is one word)", got, want)
	}
	if h := d.Hits("Nothing here: quuxify, Quuxglass."); len(h) != 0 {
		t.Fatalf("substring matched: %v", h)
	}
	if u := Load(t.TempDir() + "/missing"); !u.Configured || u.OK {
		t.Fatalf("unreadable list: %+v", u)
	}
	if n := Load(""); n.Configured {
		t.Fatal("no file is not configured")
	}
}
