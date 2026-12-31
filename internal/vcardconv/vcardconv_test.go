package vcardconv

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jscard"
	"github.com/croessner/syncbinder/internal/jsobj"
)

func converter(t testing.TB) *Converter {
	t.Helper()

	z, err := caltime.Shipped()
	if err != nil {
		t.Fatal(err)
	}

	known := func(uid string) bool { return strings.HasPrefix(uid, "urn:uuid:03") }

	return &Converter{Zones: z, Known: known, ProdID: "-//Test//Test//EN"}
}

func vcard(version, lines string) string {
	return "BEGIN:VCARD\nVERSION:" + version + "\nUID:1\n" + strings.TrimSpace(lines) + "\nEND:VCARD\n"
}

func parse(t *testing.T, s string) Object {
	t.Helper()

	var o Object
	if err := json.Unmarshal([]byte("{"+s+"}"), &o); err != nil {
		t.Fatalf("%v: %s", err, s)
	}

	return o
}

func show(v any) string {
	raw, _ := json.MarshalIndent(v, "", " ")

	return string(raw)
}

type example struct{ version, vcard, js string }

var examples = map[string]example{
	"name": {"4.0", "FN:John Q. Public\\, Esq.\nN;SORT-AS=\"Stevenson,John Philip\":Stevenson;John;Philip,Paul;Dr.;Jr.,M.D.,A.C.P.;;Jr.",
		`"name":{"full":"John Q. Public, Esq.","components":[{"kind":"surname","value":"Stevenson"},{"kind":"given","value":"John"},
		{"kind":"given2","value":"Philip"},{"kind":"given2","value":"Paul"},{"kind":"title","value":"Dr."},{"kind":"credential","value":"M.D."},
		{"kind":"credential","value":"A.C.P."},{"kind":"generation","value":"Jr."}],"sortAs":{"surname":"Stevenson","given":"John Philip"}}`},
	"ordered name": {"4.0", "FN;DERIVED=TRUE:Jane Doe\nN;JSCOMPS=\";1;0\":Doe;Jane;;;;;",
		`"name":{"isOrdered":true,"components":[{"kind":"given","value":"Jane"},{"kind":"surname","value":"Doe"}]}`},
	"order with a second place": {"4.0", "FN;DERIVED=TRUE:x\nN;JSCOMPS=\";1;2;2,1;0;6;4,1\":Stevenson;John;Philip,Paul;;Jr.,M.D.;;Jr.",
		`"name":{"isOrdered":true,"components":[{"kind":"given","value":"John"},{"kind":"given2","value":"Philip"},{"kind":"given2","value":"Paul"},
		{"kind":"surname","value":"Stevenson"},{"kind":"generation","value":"Jr."},{"kind":"credential","value":"M.D."}]}`},
	"order that is wrong": {"4.0", "FN;DERIVED=TRUE:x\nN;JSCOMPS=\";1\":Doe;Jane;;;;;",
		`"name":{"components":[{"kind":"surname","value":"Doe"},{"kind":"given","value":"Jane"}]}`},
	"address": {"4.0", "FN;DERIVED=TRUE:\nADR;PROP-ID=a;TYPE=work;CC=US:;;54321 Oak St;Reston;VA;20190;USA;;;;54321;Oak St;;;;;;",
		`"addresses":{"a":{"contexts":{"work":true},"countryCode":"US","components":[{"kind":"number","value":"54321"},{"kind":"name","value":"Oak St"},
		{"kind":"locality","value":"Reston"},{"kind":"region","value":"VA"},{"kind":"postcode","value":"20190"},{"kind":"country","value":"USA"}]}}`},
	"address with separators": {"4.0", "FN;DERIVED=TRUE:\nADR;PROP-ID=a;GEO=\"geo:12.3,78.9\";TZ=Asia/Tokyo;LABEL=\"x^ny\";JSCOMPS=\"s,\\, ;10;s, ;11;3\":;;54321 Oak St;Reston;;;;;;;54321;Oak St;;;;;;",
		`"addresses":{"a":{"isOrdered":true,"defaultSeparator":", ","full":"x\ny","coordinates":"geo:12.3,78.9","timeZone":"Asia/Tokyo",
		"components":[{"kind":"number","value":"54321"},{"kind":"separator","value":" "},{"kind":"name","value":"Oak St"},{"kind":"locality","value":"Reston"}]}}`},
	"old address": {"4.0", "FN;DERIVED=TRUE:\nADR;PROP-ID=a:;Apt 2;Oak St 5;Reston;;;",
		`"addresses":{"a":{"components":[{"kind":"apartment","value":"Apt 2"},{"kind":"name","value":"Oak St 5"},{"kind":"locality","value":"Reston"}]}}`},
	"place alone": {"4.0", "FN;DERIVED=TRUE:\nGEO;PROP-ID=g:geo:1,2\nTZ:-0500", `"addresses":{"g":{"coordinates":"geo:1,2","timeZone":"Etc/GMT+5"}}`},
	"dates": {"4.0", "FN;DERIVED=TRUE:\nBDAY;PROP-ID=b:19531015T231000Z\nBIRTHPLACE:Main Street\\, 1\nDEATHDATE;PROP-ID=d:1996\nDEATHPLACE;VALUE=uri:geo:1,2\nANNIVERSARY;PROP-ID=w:--0201",
		`"anniversaries":{"b":{"kind":"birth","date":{"@type":"Timestamp","utc":"1953-10-15T23:10:00Z"},"place":{"full":"Main Street, 1"}},
		"d":{"kind":"death","date":{"year":1996},"place":{"coordinates":"geo:1,2"}},"w":{"kind":"wedding","date":{"month":2,"day":1}}}`},
	"date that does not convert": {"4.0", "FN;DERIVED=TRUE:\nBDAY;VALUE=text:circa 1800\nBIRTHPLACE:x",
		`"vCardProps":[["bday",{},"text","circa 1800"],["birthplace",{},"unknown","x"]]`},
	"contacts": {"4.0", `FN;DERIVED=TRUE:
EMAIL;PROP-ID=a;TYPE=work;X-FOO=Bar:jqpublic@xyz.example.com
EMAIL;PROP-ID=b;PREF=1:jane_doe@example.com
EMAIL:not an address
IMPP;PROP-ID=c;PREF=1:xmpp:alice@example.com
SOCIALPROFILE;PROP-ID=d;SERVICE-TYPE=Mastodon;USERNAME=foo:https://example.com/@foo
SOCIALPROFILE;PROP-ID=e;SERVICE-TYPE=Chat;VALUE=text:peter94
TEL;PROP-ID=f;VALUE=uri;PREF=1;TYPE="voice,home,iphone":tel:+1-555-555-5555;ext=5555
TEL;PROP-ID=g;TYPE=cell:0123 45
LANG;PROP-ID=h;TYPE=work;PREF=2:fr
item1.CALURI;PROP-ID=i;MEDIATYPE=text/calendar:https://example.com/a.ics
item1.X-ABLabel:foo
FBURL;PROP-ID=j:https://example.com/b
CALADRURI;PROP-ID=k:mailto:a@example.com`,
		`"emails":{"a":{"address":"jqpublic@xyz.example.com","contexts":{"work":true},"vCardParams":{"x-foo":"Bar"}},"b":{"address":"jane_doe@example.com","pref":1}},
		"onlineServices":{"c":{"uri":"xmpp:alice@example.com","pref":1,"vCardName":"impp"},"d":{"uri":"https://example.com/@foo","service":"Mastodon","user":"foo"},
		"e":{"service":"Chat","user":"peter94"}},
		"phones":{"f":{"number":"tel:+1-555-555-5555;ext=5555","pref":1,"features":{"voice":true},"contexts":{"private":true},"vCardParams":{"type":"iphone"}},
		"g":{"number":"0123 45","features":{"mobile":true}}},
		"preferredLanguages":{"h":{"language":"fr","contexts":{"work":true},"pref":2}},
		"calendars":{"i":{"kind":"calendar","uri":"https://example.com/a.ics","mediaType":"text/calendar","label":"foo"},"j":{"kind":"freeBusy","uri":"https://example.com/b"}},
		"schedulingAddresses":{"k":{"uri":"mailto:a@example.com"}},"vCardProps":[["email",{},"text","not an address"]]`},
	"organization": {"4.0", `FN;DERIVED=TRUE:
TITLE;PROP-ID=a:Research Scientist
group1.ROLE;PROP-ID=b:Project Leader
group1.ORG;PROP-ID=o;SORT-AS="ABC":ABC\, Inc.;North American Division;Marketing`,
		`"titles":{"a":{"kind":"title","name":"Research Scientist"},"b":{"kind":"role","name":"Project Leader","organizationId":"o"}},
		"organizations":{"o":{"name":"ABC, Inc.","sortAs":"ABC","units":[{"name":"North American Division"},{"name":"Marketing"}]}}`},
	"files": {"4.0", `FN;DERIVED=TRUE:
PHOTO;PROP-ID=a:data:image/png;base64,cG5n
LOGO;PROP-ID=b;MEDIATYPE=image/gif:https://example.com/logo
SOUND;PROP-ID=c:CID:x@example.com
KEY;PROP-ID=d:https://example.com/key
SOURCE;PROP-ID=e:https://example.com/x.vcf
ORG-DIRECTORY;PROP-ID=f;INDEX=1:ldap://ldap.example.com/o=Tech
URL;PROP-ID=g:https://example.org/
CONTACT-URI;PROP-ID=h:mailto:contact@example.com
URL:www.example.org`,
		`"media":{"a":{"kind":"photo","uri":"data:image/png;base64,cG5n"},"b":{"kind":"logo","uri":"https://example.com/logo","mediaType":"image/gif"},
		"c":{"kind":"sound","uri":"CID:x@example.com"}},"cryptoKeys":{"d":{"uri":"https://example.com/key"}},
		"directories":{"e":{"kind":"entry","uri":"https://example.com/x.vcf"},"f":{"kind":"directory","uri":"ldap://ldap.example.com/o=Tech","listAs":1}},
		"links":{"g":{"uri":"https://example.org/"},"h":{"kind":"contact","uri":"mailto:contact@example.com"}},"vCardProps":[["url",{},"uri","www.example.org"]]`},
	"person": {"4.0", `FN;DERIVED=TRUE:
NICKNAME;PROP-ID=a:Johnny,Joe
GRAMGENDER:NEUTER
PRONOUNS;PROP-ID=b;PREF=2:they/them
EXPERTISE;PROP-ID=c;LEVEL=beginner;INDEX=2:Chinese literature
HOBBY;PROP-ID=d;LEVEL=high:reading
INTEREST;PROP-ID=e:r&b music
CATEGORIES:internet,a\,b
NOTE;PROP-ID=f;CREATED=20221123T150132Z;AUTHOR-NAME="John":x\ny
CREATED:19940930T143510Z
REV:19951031T222710Z
GENDER:O;intersex
LANGUAGE:de-AT`,
		`"nicknames":{"a":{"name":"Johnny"},"` + nickname + `":{"name":"Joe"}},"speakToAs":{"grammaticalGender":"neuter","pronouns":{"b":{"pronouns":"they/them","pref":2}}},
		"personalInfo":{"c":{"kind":"expertise","value":"Chinese literature","level":"low","listAs":2},"d":{"kind":"hobby","value":"reading","level":"high"},
		"e":{"kind":"interest","value":"r&b music"}},"keywords":{"internet":true,"a,b":true},
		"notes":{"f":{"note":"x\ny","created":"2022-11-23T15:01:32Z","author":{"name":"John"}}},"created":"1994-09-30T14:35:10Z","updated":"1995-10-31T22:27:10Z",
		"language":"de-AT","vCardProps":[["gender",{},"unknown","O;intersex"]]`},
	"group": {"4.0", "KIND:group\nFN:The Doe family\nMEMBER:urn:uuid:03a0e51f-d1aa-4385-8a53-e29025acd8af\nRELATED;TYPE=friend,boss:urn:uuid:x\nRELATED;VALUE=text:Please\\, call",
		`"kind":"group","name":{"full":"The Doe family"},"members":{"urn:uuid:03a0e51f-d1aa-4385-8a53-e29025acd8af":true},
		"relatedTo":{"urn:uuid:x":{"relation":{"friend":true},"vCardParams":{"type":"boss"}},"Please, call":{"relation":{}}}`},
	"languages": {"4.0", "FN;LANGUAGE=en:John Doe\nTITLE;PROP-ID=t;ALTID=1;LANGUAGE=en:Boss\nTITLE;ALTID=1;LANGUAGE=fr:Patron",
		`"language":"en","name":{"full":"John Doe"},"titles":{"t":{"kind":"title","name":"Boss"}},"localizations":{"fr":{"titles/t/name":"Patron"}}`},
	"sound of a name": {"4.0", "LANGUAGE:zh-Hant\nFN;DERIVED=TRUE:\nN;ALTID=1;LANGUAGE=zh-Hant:孫;中山;文,逸仙;;\nN;ALTID=1;PHONETIC=jyut;SCRIPT=Latn;LANGUAGE=yue:syun1;zung1saan1;man4,jat6sin1;;",
		`"language":"zh-Hant","name":{"components":[{"kind":"surname","value":"孫"},{"kind":"given","value":"中山"},{"kind":"given2","value":"文"},{"kind":"given2","value":"逸仙"}]},
		"localizations":{"yue":{"name/phoneticSystem":"jyut","name/phoneticScript":"Latn","name/components/0/phonetic":"syun1","name/components/1/phonetic":"zung1saan1",
		"name/components/2/phonetic":"man4","name/components/3/phonetic":"jat6sin1"}}`},
	"sound in the same language": {"4.0", "FN;DERIVED=TRUE:\nN;ALTID=1:Smith;John;;;\nN;ALTID=1;PHONETIC=ipa:/smɪθ/;/ˈdʒɑːn/;;;",
		`"name":{"phoneticSystem":"ipa","components":[{"kind":"surname","value":"Smith","phonetic":"/smɪθ/"},{"kind":"given","value":"John","phonetic":"/ˈdʒɑːn/"}]}`},
	"extensions": {"4.0", "FN;DERIVED=TRUE:\nitem1.X-FOO;X-BAR=Hello:World!\nitem1.TEL;PROP-ID=a:1\nJSPROP;JSPTR=\"phones/a/example.com:foo\":\"tux\"\nJSPROP;JSPTR=\"example.com:foo\":{\"bar\":1234}",
		`"phones":{"a":{"number":"1","vCardParams":{"group":"item1"},"example.com:foo":"tux"}},"example.com:foo":{"bar":1234},
		"vCardProps":[["x-foo",{"x-bar":"Hello","group":"item1"},"unknown","World!"]]`},
	"Apple": {"3.0", `PRODID:-//Apple Inc.//macOS 27//EN
N:Muster;Max;;;
FN:Max Muster
ORG:Firma;
EMAIL;type=INTERNET;type=HOME;type=pref;PROP-ID=a:max@example.org
TEL;type=CELL;type=VOICE;type=pref;PROP-ID=b:0123 456
TEL;type=MAIN;PROP-ID=b2:0123 0
item1.ADR;type=HOME;type=pref;PROP-ID=c:;;Weg 1;Ort;;12345;Deutschland
item1.X-ABADR:de
item2.URL;type=pref;PROP-ID=d:http://example.org
item2.X-ABLabel:_$!<HomePage>!$_
item3.X-ABDATE;type=pref;PROP-ID=e:2001-02-03
item3.X-ABLabel:_$!<Anniversary>!$_
item4.X-ABDATE:2001-02-04
item4.X-ABLabel:Umzug
BDAY;X-APPLE-OMIT-YEAR=1604;VALUE=date;PROP-ID=f:1604-04-12
PHOTO;ENCODING=b;TYPE=JPEG;PROP-ID=g;X-ABCROP-RECTANGLE=ABC:/9j/4A==
X-SOCIALPROFILE;type=twitter;x-user=foo;PROP-ID=h:http://twitter.com/foo
IMPP;X-SERVICE-TYPE=Skype;type=HOME;PROP-ID=i:skype:foo
X-ABShowAs:COMPANY`,
		`"prodId":"-//Apple Inc.//macOS 27//EN","name":{"full":"Max Muster","components":[{"kind":"surname","value":"Muster"},{"kind":"given","value":"Max"}]},
		"organizations":{"` + firma + `":{"name":"Firma"}},"emails":{"a":{"address":"max@example.org","contexts":{"private":true},"pref":1}},
		"phones":{"b":{"number":"0123 456","features":{"mobile":true,"voice":true},"pref":1},"b2":{"number":"0123 0","features":{"main-number":true}}},
		"addresses":{"c":{"contexts":{"private":true},"pref":1,"countryCode":"DE","components":[{"kind":"name","value":"Weg 1"},{"kind":"locality","value":"Ort"},
		{"kind":"postcode","value":"12345"},{"kind":"country","value":"Deutschland"}]}},
		"links":{"d":{"uri":"http://example.org","pref":1,"label":"HomePage"}},
		"anniversaries":{"e":{"kind":"wedding","date":{"year":2001,"month":2,"day":3}},"f":{"kind":"birth","date":{"month":4,"day":12}}},
		"media":{"g":{"kind":"photo","mediaType":"image/jpeg","uri":"data:image/jpeg;base64,/9j/4A==","vCardParams":{"x-abcrop-rectangle":"ABC"}}},
		"onlineServices":{"h":{"service":"twitter","user":"foo","uri":"http://twitter.com/foo"},"i":{"service":"Skype","uri":"skype:foo","contexts":{"private":true},"vCardName":"impp"}},
		"vCardProps":[["x-abshowas",{},"unknown","COMPANY"],["x-abdate",{"group":"item4"},"unknown","2001-02-04"],["x-ablabel",{"group":"item4"},"unknown","Umzug"]]`},
	"Apple group": {"3.0", "N:Familie;;;;\nFN:Familie\nX-ADDRESSBOOKSERVER-KIND:group\nX-ADDRESSBOOKSERVER-MEMBER:urn:uuid:ABC",
		`"kind":"group","name":{"full":"Familie","components":[{"kind":"surname","value":"Familie"}]},"members":{"ABC":true}`},
	"place in 3.0": {"3.0", "FN:x\nADR;PROP-ID=a:;;Weg 1;;;;\nGEO:1.5;-2\nTZ:+01:00",
		`"name":{"full":"x"},"addresses":{"a":{"components":[{"kind":"name","value":"Weg 1"}],"coordinates":"geo:1.5,-2","timeZone":"Etc/GMT-1"}}`},
}

// The keys of values without PROP-ID.
const (
	nickname = "NICK"
	firma    = "ORG"
)

func TestRead(t *testing.T) {
	c := converter(t)

	for name, e := range examples {
		got, v, err := c.Read(vcard(e.version, e.vcard))
		if err != nil || string(v) != e.version {
			t.Errorf("%s: %s, %v", name, v, err)

			continue
		}

		want := parse(t, `"@type":"Card","version":"2.0","uid":"1",`+e.js)
		rename(got, want, "nicknames", nickname)
		rename(got, want, "organizations", firma)

		if !jsobj.Equal(got, want) {
			t.Errorf("%s: got %s, instead of %s", name, show(jsobj.Diff(want, got)), show(jsobj.Diff(got, want)))
		}
	}
}

// rename gives the only key that is in got but not in want the name that
// stands for it.
func rename(got, want Object, collection, name string) {
	all, _ := got[collection].(Object)
	for _, key := range jsobj.Keys(all) {
		if jsobj.Inner(want[collection], key) == nil && jsobj.Inner(want[collection], name) != nil {
			all[name] = all[key]
			delete(all, key)
		}
	}
}

// TestRoundTrip: nothing gets lost in either version, whatever version it came
// from.
func TestRoundTrip(t *testing.T) {
	c := converter(t)

	for name, e := range examples {
		from, _, err := c.Read(vcard(e.version, e.vcard))
		if err != nil {
			continue
		}

		for _, v := range []Version{V3, V4} {
			text := c.Write(from, v)

			got, _, err := c.Read(text)
			if err != nil {
				t.Errorf("%s in %s: %v\n%s", name, v, err, text)

				continue
			}

			delete(got, "prodId")

			want := jsobj.Clone(from)
			delete(want, "prodId")

			// Version 3.0 demands a full name, and has simpler addresses and numbers.
			if v == V3 {
				for _, name := range []string{"name", "addresses", "phones", "anniversaries", "media"} {
					delete(got, name)
					delete(want, name)
				}
			}

			if got, want = jscard.Simplify(got), jscard.Simplify(want); !jsobj.Equal(got, want) {
				t.Errorf("%s in %s: got %s, instead of %s\n%s", name, v, show(jsobj.Diff(want, got)), show(jsobj.Diff(got, want)), text)
			}
		}
	}
}

func TestWrite(t *testing.T) {
	c := converter(t)
	card := parse(t, `"@type":"Card","version":"1.0","uid":"1","name":{"components":[{"kind":"given","value":"Max"},{"kind":"surname","value":"Muster"},{"kind":"title","value":"Dr."}]},
		"phones":{"a":{"number":"tel:+49-123","label":"Boot"}},"media":{"p":{"kind":"photo","uri":"data:image/png;base64,cG5n"}},
		"links":{"l":{"uri":"https://example.org/","label":"HomePage"}},"anniversaries":{"w":{"kind":"wedding","date":{"year":2001,"month":2,"day":3}}},
		"addresses":{"a":{"full":"Weg 1\nOrt"},"b":{"countryCode":"DE","components":[{"kind":"number","value":"5"},{"kind":"name","value":"Weg"},{"kind":"floor","value":"2"}]}},
		"members":{"urn:uuid:X":true,"Y":true,"0F51C2C8-3D1E-4F3B-9C5B-7A3A3F0F5D11":true},"kind":"group"`)

	for v, want := range map[Version][]string{
		V3: {
			"FN:Dr. Max Muster", "N:Muster;Max;;Dr.;", "item1.TEL;PROP-ID=a:+49-123", "item1.X-ABLabel:Boot", "item2.X-ABLabel:_$!<HomePage>!$_",
			"PHOTO;ENCODING=b;TYPE=PNG;PROP-ID=p:cG5n", "ADR;PROP-ID=a:;;Weg 1\\nOrt;;;;", "item3.ADR;PROP-ID=b:;2;5 Weg;;;;", "item3.X-ABADR:de",
			"item4.X-ABDATE;VALUE=date;PROP-ID=w:2001-02-03", "item4.X-ABLabel:_$!<Anniversary>!$_",
			"X-ADDRESSBOOKSERVER-MEMBER:urn:uuid:X", "X-ADDRESSBOOKSERVER-MEMBER:urn:uuid:Y", "X-ADDRESSBOOKSERVER-KIND:group",
		},
		V4: {
			"FN;DERIVED=TRUE:Dr. Max Muster", "N:Muster;Max;;Dr.;;;", "item1.TEL;VALUE=URI;PROP-ID=a:tel:+49-123", "PHOTO;PROP-ID=p:data:image/png;base64,cG5n",
			"ADR;LABEL=\"Weg 1^nOrt\";PROP-ID=a:;;;;;;;;;;;;;;;;;", "ADR;CC=DE;PROP-ID=b:;2;5 Weg;;;;;;;2;5;Weg;;;;;;", "ANNIVERSARY;PROP-ID=w:20010203", "UID;VALUE=text:1", "MEMBER:urn:uuid:X",
			"MEMBER:urn:uuid:0F51C2C8-3D1E-4F3B-9C5B-7A3A3F0F5D11", `JSPROP;JSPTR="members/Y":true`,
		},
	} {
		text := c.Write(card, v)

		lines := strings.Split(strings.ReplaceAll(text, "\r\n ", ""), "\r\n")
		for _, line := range want {
			if !slices.Contains(lines, line) {
				t.Errorf("%s: %s is missing in\n%s", v, line, text)
			}
		}
	}
}

// The programs of Apple take the first word of TYPE that they know: this is
// what they write for their labels, and what they need to read them again.
func TestAppleLabels(t *testing.T) {
	c := converter(t)

	for given, want := range map[string]string{
		"TEL;type=IPHONE;type=CELL;type=VOICE;type=pref": "TEL;TYPE=iphone,cell,voice,pref",
		"TEL;type=APPLEWATCH;type=CELL;type=VOICE":       "TEL;TYPE=applewatch,cell,voice",
		"TEL;type=CELL;type=VOICE":                       "TEL;TYPE=cell,voice",
		"TEL;type=MAIN":                                  "TEL;TYPE=main",
		"TEL;type=OTHER;type=FAX":                        "TEL;TYPE=other,fax",
		"TEL;type=HOME;type=FAX":                         "TEL;TYPE=home,fax",
	} {
		card, v, err := c.Read("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:1\r\nN:Test;Erika;;;\r\nFN:Erika Test\r\n" + given + ":+49305550100\r\nEND:VCARD\r\n")
		if err != nil {
			t.Fatal(err)
		}

		if text := c.Write(card, v); !strings.Contains(text, "\r\n"+want+";PROP-ID=") {
			t.Errorf("%s: %s is missing in\n%s", given, want, text)
		}
	}

	if text := c.Write(parse(t, `"@type":"Card","version":"1.0","uid":"1","phones":{"a":{"number":"1","features":{"main-number":true}}}`), V4); !strings.Contains(text, "TEL;TYPE=main-number;") {
		t.Error("4.0 has a word of its own:", text)
	}
}

func TestReadErrors(t *testing.T) {
	c := converter(t)

	for name, tc := range map[string]struct {
		text string
		want error
	}{
		"garbage":     {"x", ErrInvalid},
		"two":         {vcard("4.0", "FN:x") + vcard("4.0", "FN:x"), ErrResource},
		"no UID":      {"BEGIN:VCARD\nVERSION:4.0\nFN:x\nEND:VCARD", ErrResource},
		"version 2.1": {vcard("2.1", "FN:x"), ErrVersion},
		"calendar":    {"BEGIN:VCALENDAR\nVERSION:2.0\nEND:VCALENDAR", ErrResource},
	} {
		if _, _, err := c.Read(tc.text); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMembers(t *testing.T) {
	c := converter(t)
	c.Known = func(uid string) bool { return uid == "urn:uuid:A" }

	got, _, err := c.Read(vcard("3.0", "FN:x\nX-ADDRESSBOOKSERVER-MEMBER:urn:uuid:A\nX-ADDRESSBOOKSERVER-MEMBER:urn:uuid:B"))
	if want := (Object{"urn:uuid:A": true, "B": true}); err != nil || !jsobj.Equal(got["members"], want) {
		t.Errorf("%v, %v", got["members"], err)
	}
}

func FuzzRead(f *testing.F) {
	for _, e := range examples {
		f.Add(vcard(e.version, e.vcard))
	}

	c := converter(f)

	f.Fuzz(func(t *testing.T, s string) {
		got, _, err := c.Read(s)
		if err != nil {
			return
		}

		for _, v := range []Version{V3, V4} {
			text := c.Write(got, v)
			if _, _, err := c.Read(text); err != nil {
				t.Fatalf("%v\n%s", err, text)
			}
		}
	})
}
