// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jsschema

import "testing"

func TestForms(t *testing.T) {
	for _, c := range []struct {
		what      string
		is        func(string) bool
		good, bad []string
	}{
		{
			"language", IsLanguage,
			[]string{"de", "de-DE", "zh-Hant-TW", "sl-rozaj-1994", "en-a-bbb-x-a", "x-private", "i-klingon", "art-lojban", "es-419", "zh-min-nan"},
			[]string{"", "x", "d", "de-", "de-x", "de-a", "de-a-b", "de_DE", "abcdefghi", "de-DE-DE1-", "123"},
		},
		{
			"geo", IsGeo,
			[]string{"geo:1,2", "geo:-90,180", "geo:48.2,16.3,183", "GEO:1,2;crs=wgs84;u=40", "geo:323482,4306480;crs=EPSG-32618", "geo:1,2;a=b%20c;d"},
			[]string{"geo:abc", "geo:1", "geo:91,0", "geo:0,181", "geo:91,0;crs=wgs84", "geo:1,2;u=x;", "geo: 1,2", "geo:1,2;a=%2", "1,2"},
		},
		{"UUID", IsUUID, []string{"8297C37D-BA2D-4476-91AE-c1eaa364f8e1"}, []string{"8297C37DBA2D447691AEC1EAA364F8E1", "x"}},
	} {
		for _, s := range c.good {
			if !c.is(s) {
				t.Errorf("%s: %q is refused", c.what, s)
			}
		}

		for _, s := range c.bad {
			if c.is(s) {
				t.Errorf("%s: %q is taken", c.what, s)
			}
		}
	}
}
