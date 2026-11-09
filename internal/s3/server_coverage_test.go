package s3_test

import (
	"encoding/xml"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tildoc/tildoc/internal/s3"
)

func TestTagging(t *testing.T) {
	t.Parallel()
	c, _, _ := setup(t)
	c.must("PUT", "/alice/a.txt", []byte("a"), nil, 200)
	type tagset struct {
		XMLName xml.Name `xml:"Tagging"`
		Tags    []struct {
			Key string `xml:"Key"`
		} `xml:"TagSet>Tag"`
	}
	read := func() string {
		var ts tagset
		if err := xml.Unmarshal(c.must("GET", "/alice/a.txt?tagging", nil, nil, 200), &ts); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range ts.Tags {
			out = append(out, x.Key)
		}
		return strings.Join(out, ",")
	}
	if got := read(); got != "" {
		t.Fatalf("new object has tags: %q", got)
	}
	body := []byte(`<Tagging><TagSet><Tag><Key>red</Key><Value>x</Value></Tag><Tag><Key>blue</Key><Value></Value></Tag></TagSet></Tagging>`)
	c.must("PUT", "/alice/a.txt?tagging", body, nil, 200)
	if got := read(); got != "blue,red" && got != "red,blue" {
		t.Fatalf("after put: %q", got)
	}
	// PUT replaces
	c.must("PUT", "/alice/a.txt?tagging", []byte(`<Tagging><TagSet><Tag><Key>green</Key></Tag></TagSet></Tagging>`), nil, 200)
	if got := read(); got != "green" {
		t.Fatalf("after replace: %q", got)
	}
	c.must("PUT", "/alice/a.txt?tagging", []byte(`not xml`), nil, 400)
	var many strings.Builder
	many.WriteString("<Tagging><TagSet>")
	for i := 0; i < 51; i++ {
		many.WriteString("<Tag><Key>k</Key></Tag>")
	}
	many.WriteString("</TagSet></Tagging>")
	c.must("PUT", "/alice/a.txt?tagging", []byte(many.String()), nil, 400)
	if got := read(); got != "green" {
		t.Fatalf("a refused put changed the tags: %q", got)
	}
	c.must("GET", "/alice/none.txt?tagging", nil, nil, 404)
	c.must("PUT", "/alice/none.txt?tagging", body, nil, 404)
}

func TestDeleteTaggingClears(t *testing.T) {
	t.Parallel()
	c, _, _ := setup(t)
	c.must("PUT", "/alice/a.txt", []byte("a"), nil, 200)
	c.must("PUT", "/alice/a.txt?tagging", []byte(`<Tagging><TagSet><Tag><Key>green</Key></Tag></TagSet></Tagging>`), nil, 200)
	c.must("DELETE", "/alice/a.txt?tagging", nil, nil, 204)
	if got := string(c.must("GET", "/alice/a.txt?tagging", nil, nil, 200)); strings.Contains(got, "green") {
		t.Fatalf("tag survived: %s", got)
	}
}

func TestAuthRefusals(t *testing.T) {
	t.Parallel()
	c, _, _ := setup(t)
	c.must("PUT", "/alice/a.txt", []byte("a"), nil, 200)
	get := func(mod func(*http.Request)) int {
		r, _ := http.NewRequest("GET", c.base+"/alice/a.txt", nil)
		mod(r)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	empty := hashHex(nil)
	for name, tc := range map[string]struct {
		mod  func(*http.Request)
		want int
	}{
		"anonymous":    {func(r *http.Request) {}, 403},
		"sigv2":        {func(r *http.Request) { r.Header.Set("Authorization", "AWS AK:sig") }, 403},
		"wrong secret": {func(r *http.Request) { s3.SignRequest(r, c.ak, "wrong", "us-east-1", empty, time.Now()) }, 403},
		"unknown key": {func(r *http.Request) {
			s3.SignRequest(r, "DKNOSUCHKEY000000000", c.secret, "us-east-1", empty, time.Now())
		}, 403},
		"too old": {func(r *http.Request) {
			s3.SignRequest(r, c.ak, c.secret, "us-east-1", empty, time.Now().Add(-time.Hour))
		}, 403},
		"valid": {func(r *http.Request) { s3.SignRequest(r, c.ak, c.secret, "us-east-1", empty, time.Now()) }, 200},
	} {
		t.Run(name, func(t *testing.T) {
			if got := get(tc.mod); got != tc.want {
				t.Fatalf("%d, want %d", got, tc.want)
			}
		})
	}
}

func TestPayloadMismatchStoresNothing(t *testing.T) {
	t.Parallel()
	c, _, _ := setup(t)
	c.must("PUT", "/alice/a.txt", []byte("original"), nil, 200)
	c.must("PUT", "/alice/a.txt", []byte("tampered"), map[string]string{"X-Amz-Content-Sha256": strings.Repeat("0", 64)}, 400)
	if got := c.must("GET", "/alice/a.txt", nil, nil, 200); string(got) != "original" {
		t.Fatalf("%q", got)
	}
	c.must("PUT", "/alice/n.txt", []byte("x"), map[string]string{"X-Amz-Content-Sha256": strings.Repeat("0", 64)}, 400)
	c.must("GET", "/alice/n.txt", nil, nil, 404)
}

func TestRestrictedAccessKeys(t *testing.T) {
	t.Parallel()
	c, env, p := setup(t)
	c.must("PUT", "/alice/a.txt", []byte("a"), nil, 200)
	sp, err := env.Svc.GetSpace(t.Context(), p, "alice")
	if err != nil {
		t.Fatal(err)
	}
	key, secret, err := env.Svc.CreateAccessKey(t.Context(), p, "ro", sp.ID, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	ro := &s3client{t: t, base: c.base, ak: key.ID, secret: secret}
	if got := ro.must("GET", "/alice/a.txt", nil, nil, 200); string(got) != "a" {
		t.Fatalf("%q", got)
	}
	ro.must("PUT", "/alice/a.txt", []byte("changed"), nil, 403)
	ro.must("PUT", "/alice/n.txt", []byte("new"), nil, 403)
	ro.must("DELETE", "/alice/a.txt", nil, nil, 403)
	ro.must("PUT", "/alice/a.txt?tagging", []byte(`<Tagging><TagSet><Tag><Key>x</Key></Tag></TagSet></Tagging>`), nil, 403)
	if got := c.must("GET", "/alice/a.txt", nil, nil, 200); string(got) != "a" {
		t.Fatalf("%q", got)
	}
}

func TestInvalidKeysAreRefused(t *testing.T) {
	t.Parallel()
	c, _, _ := setup(t)
	for _, key := range []string{"/alice/a/%2E%2E/b", "/alice/a//b", "/alice/a%00b"} {
		c.must("PUT", key, []byte("x"), nil, 400)
	}
	c.must("PUT", "/nosuchbucket/a.txt", []byte("x"), nil, 404)
}

func TestListUploadsFiltersByPrefix(t *testing.T) {
	t.Parallel()
	c, _, _ := setup(t)
	for _, k := range []string{"x/one.bin", "y/two.bin"} {
		c.must("POST", "/alice/"+k+"?uploads", nil, nil, 200)
	}
	var res struct {
		Uploads []struct{ Key string } `xml:"Upload"`
	}
	if err := xml.Unmarshal(c.must("GET", "/alice?uploads&prefix=x/", nil, nil, 200), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Uploads) != 1 || res.Uploads[0].Key != "x/one.bin" {
		t.Fatalf("%+v", res.Uploads)
	}
}

func TestAclIsReadOnlyView(t *testing.T) {
	t.Parallel()
	c, _, _ := setup(t)
	if got := c.must("GET", "/alice?acl", nil, nil, 200); !strings.Contains(string(got), "FULL_CONTROL") {
		t.Fatalf("%s", got)
	}
}
