package s3

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/tildoc/tildoc/internal/core"
)

const (
	covSecret = "secret-for-coverage"
	covRegion = "us-east-1"
)

var covTime = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

func covReq(t *testing.T, method, target string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, "http://s3.example"+target, nil)
	r.Host = "s3.example"
	SignRequest(r, "AK", covSecret, covRegion, emptySHA256, covTime)
	return r
}

func wantCode(t *testing.T, err *Error, code string) {
	t.Helper()
	if code == "" {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if err == nil || err.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
}

func TestAWSEncode(t *testing.T) {
	for _, tc := range []struct {
		in        string
		keepSlash bool
		want      string
	}{
		{"AZaz09-_.~", false, "AZaz09-_.~"},
		{"a b", false, "a%20b"},
		{"a+b", false, "a%2Bb"},
		{"a/b", false, "a%2Fb"},
		{"a/b", true, "a/b"},
		{"ä", false, "%C3%A4"},
		{"", false, ""},
	} {
		if got := awsEncode(tc.in, tc.keepSlash); got != tc.want {
			t.Errorf("awsEncode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCanonicalURI(t *testing.T) {
	for in, want := range map[string]string{
		"":          "/",
		"/":         "/",
		"/a%2Fb/c":  "/a%2Fb/c",
		"/a b":      "/a%20b",
		"/%ZZ":      "/%25ZZ",
		"/a%252Fb":  "/a%252Fb",
		"/x+y":      "/x%2By",
		"//double/": "//double/",
	} {
		if got := canonicalURI(in); got != want {
			t.Errorf("canonicalURI(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCanonicalQuery(t *testing.T) {
	for _, tc := range []struct {
		in   string
		skip bool
		want string
	}{
		{"", false, ""},
		{"b=2&a=1", false, "a=1&b=2"},
		{"a=2&a=1", false, "a=1&a=2"},
		{"flag", false, "flag="},
		{"a=x+y", false, "a=x%20y"},
		{"a=%2F", false, "a=%2F"},
		{"a=%ZZ", false, "a=%25ZZ"},
		{"&&a=1&", false, "a=1"},
		{"X-Amz-Signature=abc&a=1", true, "a=1"},
		{"X-Amz-Signature=abc&a=1", false, "X-Amz-Signature=abc&a=1"},
	} {
		if got := canonicalQuery(tc.in, tc.skip); got != tc.want {
			t.Errorf("canonicalQuery(%q, %v) = %q, want %q", tc.in, tc.skip, got, tc.want)
		}
	}
}

func TestParseCredential(t *testing.T) {
	c, ok := parseCredential("AK/20260304/eu/s3/aws4_request")
	if !ok || c != (credential{"AK", "20260304", "eu", "s3"}) || c.scope() != "20260304/eu/s3/aws4_request" {
		t.Fatalf("%+v %v", c, ok)
	}
	for _, bad := range []string{"", "AK", "AK/d/r/s3", "AK/d/r/s3/other", "AK/d/r/s3/aws4_request/x"} {
		if _, ok := parseCredential(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseAuthHeader(t *testing.T) {
	const cred = "Credential=AK/20260304/us-east-1/s3/aws4_request"
	for name, tc := range map[string]struct {
		auth, date, code string
	}{
		"ok":                {auth: "AWS4-HMAC-SHA256 " + cred + ", SignedHeaders=host, Signature=ab", date: "20260304T050607Z"},
		"sigv2":             {auth: "AWS AK:sig", code: "AccessDenied"},
		"bad credential":    {auth: "AWS4-HMAC-SHA256 Credential=AK, SignedHeaders=host, Signature=ab", code: "AuthorizationHeaderMalformed"},
		"no credential":     {auth: "AWS4-HMAC-SHA256 SignedHeaders=host, Signature=ab", code: "AuthorizationHeaderMalformed"},
		"no signature":      {auth: "AWS4-HMAC-SHA256 " + cred + ", SignedHeaders=host", code: "AuthorizationHeaderMalformed"},
		"no signed headers": {auth: "AWS4-HMAC-SHA256 " + cred + ", Signature=ab", code: "AuthorizationHeaderMalformed"},
		"no date":           {auth: "AWS4-HMAC-SHA256 " + cred + ", SignedHeaders=host, Signature=ab", code: "AccessDenied"},
		"bad date":          {auth: "AWS4-HMAC-SHA256 " + cred + ", SignedHeaders=host, Signature=ab", date: "20260304", code: "AccessDenied"},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://s3.example/", nil)
			r.Header.Set("Authorization", tc.auth)
			if tc.date != "" {
				r.Header.Set("X-Amz-Date", tc.date)
			}
			_, err := parseAuth(r)
			wantCode(t, err, tc.code)
		})
	}
}

func TestParseAuthDateHeaderFallback(t *testing.T) {
	r := httptest.NewRequest("GET", "http://s3.example/", nil)
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AK/20260304/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=ab")
	r.Header.Set("Date", covTime.Format(http.TimeFormat))
	ai, err := parseAuth(r)
	wantCode(t, err, "")
	if !ai.Time.Equal(covTime) {
		t.Fatalf("time %v", ai.Time)
	}
}

func TestParseAuthPresigned(t *testing.T) {
	const (
		alg  = "X-Amz-Algorithm=AWS4-HMAC-SHA256"
		cred = "X-Amz-Credential=AK%2F20260304%2Fus-east-1%2Fs3%2Faws4_request"
		date = "X-Amz-Date=20260304T050607Z"
		rest = "X-Amz-SignedHeaders=host&X-Amz-Signature=ab"
	)
	for name, tc := range map[string]struct{ q, code string }{
		"anonymous":   {"a=b", "AccessDenied"},
		"algorithm":   {"X-Amz-Algorithm=MD5&" + cred + "&" + date + "&X-Amz-Expires=60&" + rest, "AccessDenied"},
		"credential":  {alg + "&X-Amz-Credential=AK&" + date + "&X-Amz-Expires=60&" + rest, "AuthorizationHeaderMalformed"},
		"date":        {alg + "&" + cred + "&X-Amz-Date=yesterday&X-Amz-Expires=60&" + rest, "AccessDenied"},
		"expires 0":   {alg + "&" + cred + "&" + date + "&X-Amz-Expires=0&" + rest, "AccessDenied"},
		"negative":    {alg + "&" + cred + "&" + date + "&X-Amz-Expires=-1&" + rest, "AccessDenied"},
		"not numeric": {alg + "&" + cred + "&" + date + "&X-Amz-Expires=1h&" + rest, "AccessDenied"},
		"over a week": {alg + "&" + cred + "&" + date + "&X-Amz-Expires=604801&" + rest, "AccessDenied"},
		"one week":    {alg + "&" + cred + "&" + date + "&X-Amz-Expires=604800&" + rest, ""},
		"one second":  {alg + "&" + cred + "&" + date + "&X-Amz-Expires=1&" + rest, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseAuth(httptest.NewRequest("GET", "http://s3.example/?"+tc.q, nil))
			wantCode(t, err, tc.code)
		})
	}
}

func TestVerifySkewBoundary(t *testing.T) {
	r := covReq(t, "GET", "/b/k")
	ai, perr := parseAuth(r)
	wantCode(t, perr, "")
	for _, tc := range []struct {
		d    time.Duration
		code string
	}{
		{maxSkew, ""}, {-maxSkew, ""},
		{maxSkew + time.Second, "RequestTimeTooSkewed"}, {-maxSkew - time.Second, "RequestTimeTooSkewed"},
	} {
		_, err := ai.verify(r, covSecret, covTime.Add(tc.d))
		wantCode(t, err, tc.code)
	}
}

func TestVerifyDetectsTampering(t *testing.T) {
	for name, tamper := range map[string]func(*http.Request){
		"method":      func(r *http.Request) { r.Method = "DELETE" },
		"path":        func(r *http.Request) { r.URL.Path = "/b/other" },
		"query added": func(r *http.Request) { r.URL.RawQuery = "versions" },
		"host":        func(r *http.Request) { r.Host = "evil.example" },
		"date header": func(r *http.Request) { r.Header.Set("X-Amz-Date", "20260304T050608Z") },
		"payload":     func(r *http.Request) { r.Header.Set("X-Amz-Content-Sha256", strings.Repeat("0", 64)) },
	} {
		t.Run(name, func(t *testing.T) {
			r := covReq(t, "GET", "/b/k")
			ai, perr := parseAuth(r)
			wantCode(t, perr, "")
			tamper(r)
			_, err := ai.verify(r, covSecret, covTime)
			wantCode(t, err, "SignatureDoesNotMatch")
		})
	}
}

func TestVerifyScopeRules(t *testing.T) {
	sign := func() (*http.Request, *authInfo) {
		r := covReq(t, "GET", "/b/k")
		ai, perr := parseAuth(r)
		wantCode(t, perr, "")
		return r, ai
	}
	r, ai := sign()
	ai.Cred.Service = "iam"
	_, err := ai.verify(r, covSecret, covTime)
	wantCode(t, err, "AuthorizationHeaderMalformed")

	r, ai = sign()
	ai.Cred.Date = "20260305"
	_, err = ai.verify(r, covSecret, covTime)
	wantCode(t, err, "AuthorizationHeaderMalformed")

	r, ai = sign()
	ai.SignedHeaders = []string{"x-amz-date"}
	_, err = ai.verify(r, covSecret, covTime)
	wantCode(t, err, "AccessDenied")

	r, ai = sign()
	r.Header.Del("X-Amz-Content-Sha256")
	_, err = ai.verify(r, covSecret, covTime)
	wantCode(t, err, "InvalidRequest")

	// the hex form of the signature is compared exactly
	r, ai = sign()
	ai.Signature = strings.ToUpper(ai.Signature)
	_, err = ai.verify(r, covSecret, covTime)
	wantCode(t, err, "SignatureDoesNotMatch")
}

func TestPresignedWindow(t *testing.T) {
	raw, err := PresignURL("GET", "http://s3.example/b/k", "AK", covSecret, covRegion, covTime, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	get := func(u string) (*http.Request, *authInfo) {
		r := httptest.NewRequest("GET", u, nil)
		r.Host = "s3.example"
		ai, perr := parseAuth(r)
		wantCode(t, perr, "")
		return r, ai
	}
	for _, tc := range []struct {
		d    time.Duration
		code string
	}{
		{0, ""}, {10 * time.Minute, ""},
		{10*time.Minute + time.Second, "AccessDenied"},
		{-maxSkew, ""}, {-maxSkew - time.Second, "AccessDenied"},
	} {
		r, ai := get(raw)
		_, verr := ai.verify(r, covSecret, covTime.Add(tc.d))
		wantCode(t, verr, tc.code)
	}
	// the method and every other parameter are signed
	r, ai := get(raw)
	r.Method = "DELETE"
	_, verr := ai.verify(r, covSecret, covTime)
	wantCode(t, verr, "SignatureDoesNotMatch")
	r, ai = get(strings.Replace(raw, "X-Amz-Expires=600", "X-Amz-Expires=6000", 1))
	_, verr = ai.verify(r, covSecret, covTime)
	wantCode(t, verr, "SignatureDoesNotMatch")
	r, ai = get(raw + "&extra=1")
	_, verr = ai.verify(r, covSecret, covTime)
	wantCode(t, verr, "SignatureDoesNotMatch")
}

func TestHeaderValue(t *testing.T) {
	r := httptest.NewRequest("PUT", "http://s3.example/", strings.NewReader("abc"))
	r.Host = "h.example"
	r.Header.Del("Content-Length")
	r.ContentLength = 3
	r.TransferEncoding = []string{"chunked"}
	r.Header.Add("X-Multi", "a   b")
	r.Header.Add("X-Multi", " c ")
	for name, want := range map[string]string{"host": "h.example", "content-length": "3", "transfer-encoding": "chunked", "x-multi": "a b,c", "x-none": ""} {
		if got := headerValue(r, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	r = httptest.NewRequest("GET", "http://s3.example/", nil)
	r.Header.Del("Content-Length")
	if got := headerValue(r, "content-length"); got != "" {
		t.Errorf("no body: %q", got)
	}
}

func TestChecksumVectors(t *testing.T) {
	for algo, want := range map[string]string{
		"crc32":     "cbf43926",
		"CRC32C":    "e3069283",
		"crc64nvme": "ae8b14860a799888",
		"sha1":      "f7c3bc1d808e04732adf679965ccc34ca7ae3441",
		"sha256":    "15e2b0d3c33891ebb0f1ef609ec419420c20e320ce94c65fbc8c3312448eb225",
	} {
		h := checksumHash(algo)
		if h == nil {
			t.Fatalf("%s unknown", algo)
		}
		io.WriteString(h, "123456789")
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			t.Errorf("%s = %s, want %s", algo, got, want)
		}
	}
	if checksumHash("md5") != nil || checksumHash("") != nil {
		t.Error("unknown algorithms must give nil")
	}
}

func bodyOf(t *testing.T, payload, data string, hdr map[string]string) (string, error) {
	t.Helper()
	r := httptest.NewRequest("PUT", "http://s3.example/b/k", strings.NewReader(data))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	ai := &authInfo{Cred: credential{"AK", "20260304", covRegion, "s3"}, AmzDate: covTime.Format(timeFormat), Signature: "seed"}
	rd, _, perr := bodyReader(r, payload, ai, covSecret)
	if perr != nil {
		return "", perr
	}
	b, err := io.ReadAll(rd)
	return string(b), err
}

func errCode(t *testing.T, err error, code string) {
	t.Helper()
	if code == "" {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	var se *Error
	if !errors.As(err, &se) || se.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
}

func TestBodyVerification(t *testing.T) {
	const data = "hello world"
	sum := sha256Hex(data)
	h := checksumHash("crc32")
	io.WriteString(h, data)
	crc := encodeChecksum(h)
	const md5OK, md5Bad = "XrY7u+Ae7tCTyyK7j1rNww==", "AAAAAAAAAAAAAAAAAAAAAA=="
	for name, tc := range []struct {
		payload string
		hdr     map[string]string
		code    string
	}{
		0: {payload: sum},
		1: {payload: strings.ToUpper(sum)},
		2: {payload: strings.Repeat("0", 64), code: "XAmzContentSHA256Mismatch"},
		3: {payload: "short", code: "InvalidArgument"},
		4: {payload: strings.Repeat("z", 64), code: "InvalidArgument"},
		5: {payload: unsignedPayload},
		6: {payload: unsignedPayload, hdr: map[string]string{"Content-MD5": md5OK}},
		7: {payload: unsignedPayload, hdr: map[string]string{"Content-MD5": md5Bad}, code: "BadDigest"},
		8: {payload: unsignedPayload, hdr: map[string]string{"X-Amz-Checksum-Crc32": crc}},
		9: {payload: unsignedPayload, hdr: map[string]string{"X-Amz-Checksum-Crc32": "AAAAAA=="}, code: "BadDigest"},
	} {
		t.Run(fmt.Sprint(name), func(t *testing.T) {
			got, err := bodyOf(t, tc.payload, data, tc.hdr)
			errCode(t, err, tc.code)
			if tc.code == "" && got != data {
				t.Fatalf("body %q", got)
			}
		})
	}
}

func TestVerifierReportsMismatchInsteadOfEOF(t *testing.T) {
	// callers commit on EOF: the error has to come in its place
	r := httptest.NewRequest("PUT", "http://s3.example/", iotest.DataErrReader(strings.NewReader("data")))
	rd, _, perr := bodyReader(r, strings.Repeat("0", 64), nil, "")
	if perr != nil {
		t.Fatal(perr)
	}
	_, err := io.ReadAll(rd)
	errCode(t, err, "XAmzContentSHA256Mismatch")
}

func TestTrailerChecksum(t *testing.T) {
	data := []byte("trailer body")
	good := string(EncodeUnsignedTrailer(data, 4))
	got, err := bodyOf(t, streamingUnsignT, good, map[string]string{"X-Amz-Trailer": "x-amz-checksum-crc32"})
	errCode(t, err, "")
	if got != string(data) {
		t.Fatalf("body %q", got)
	}
	_, err = bodyOf(t, streamingUnsignT, strings.Replace(good, "trai", "TRAI", 1), map[string]string{"X-Amz-Trailer": "x-amz-checksum-crc32"})
	errCode(t, err, "BadDigest")
	// announced, but the value never comes
	cut := good[:strings.Index(good, "x-amz-checksum")] + "\r\n"
	_, err = bodyOf(t, streamingUnsignT, cut, map[string]string{"X-Amz-Trailer": "x-amz-checksum-crc32"})
	errCode(t, err, "InvalidRequest")
}

func chunked(body string, signed, trailer bool) *chunkedReader {
	c := &chunkedReader{br: bufio.NewReader(strings.NewReader(body)), signed: signed, trailer: trailer}
	if signed {
		c.key = signingKey(covSecret, "20260304", covRegion, "s3")
		c.amzDate = covTime.Format(timeFormat)
		c.scope = "20260304/" + covRegion + "/s3/aws4_request"
		c.prevSig = "seed"
	}
	return c
}

func TestChunkedMalformed(t *testing.T) {
	over := fmt.Sprintf("%x", maxChunkSize+1)
	for name, tc := range map[string]struct {
		body string
		code string
	}{
		"no size":          {"", "IncompleteBody"},
		"not hex":          {"xyz\r\n", "IncompleteBody"},
		"negative":         {"-5\r\nabcde\r\n0\r\n\r\n", "IncompleteBody"},
		"over the maximum": {over + "\r\n", "IncompleteBody"},
		"short data":       {"10\r\nabc", "IncompleteBody"},
		"no crlf":          {"3\r\nabcX\r\n0\r\n", "IncompleteBody"},
		"no final chunk":   {"3\r\nabc\r\n", "IncompleteBody"},
		"complete":         {"3\r\nabc\r\n0\r\n\r\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := io.ReadAll(chunked(tc.body, false, false))
			errCode(t, err, tc.code)
		})
	}
}

// signedChunks builds a signed body; sign may change the signature of chunk i.
func signedChunks(chunks []string, sign func(i int, sig string) string) string {
	c := chunked("", true, false)
	prev := c.prevSig
	var b strings.Builder
	for i, ch := range append(chunks, "") {
		sts := "AWS4-HMAC-SHA256-PAYLOAD\n" + c.amzDate + "\n" + c.scope + "\n" + prev + "\n" + emptySHA256 + "\n" + sha256Hex(ch)
		sig := hex.EncodeToString(hmacSHA256(c.key, sts))
		prev = sig
		if sign != nil {
			sig = sign(i, sig)
		}
		fmt.Fprintf(&b, "%x;chunk-signature=%s\r\n%s\r\n", len(ch), sig, ch)
	}
	return b.String()
}

func TestSignedChunks(t *testing.T) {
	good := signedChunks([]string{"abc", "defg"}, nil)
	got, err := io.ReadAll(chunked(good, true, false))
	errCode(t, err, "")
	if string(got) != "abcdefg" {
		t.Fatalf("%q", got)
	}
	bad := signedChunks([]string{"abc", "defg"}, func(i int, s string) string {
		if i == 1 {
			return strings.Repeat("0", 64)
		}
		return s
	})
	_, err = io.ReadAll(chunked(bad, true, false))
	errCode(t, err, "SignatureDoesNotMatch")
	// chunks are chained: the same data in another order must fail
	reorder := signedChunks([]string{"defg", "abc"}, nil)
	first := strings.SplitAfterN(good, "\r\n", 3)
	second := strings.SplitAfterN(reorder, "\r\n", 3)
	_, err = io.ReadAll(chunked(second[0]+second[1]+first[2], true, false))
	errCode(t, err, "SignatureDoesNotMatch")
	_, err = io.ReadAll(chunked("3\r\nabc\r\n0\r\n\r\n", true, false))
	errCode(t, err, "SignatureDoesNotMatch")
	// a zero-length final chunk with no signature must not end the stream
	_, err = io.ReadAll(chunked("0\r\n\r\n", true, false))
	errCode(t, err, "SignatureDoesNotMatch")
}

func signedTrailerBody(tamper bool) string {
	c := chunked("", true, true)
	body := signedChunks([]string{"abc"}, nil)
	lines := strings.Split(strings.TrimSpace(body), "\r\n")
	zero := lines[2]
	lastSig := zero[strings.Index(zero, "=")+1:]
	canon := "x-amz-checksum-crc32:AAAA\n"
	sts := "AWS4-HMAC-SHA256-TRAILER\n" + c.amzDate + "\n" + c.scope + "\n" + lastSig + "\n" + sha256Hex(canon)
	sig := hex.EncodeToString(hmacSHA256(c.key, sts))
	value := "AAAA"
	if tamper {
		value = "BBBB"
	}
	return strings.Join(lines, "\r\n") + "\r\nx-amz-checksum-crc32:" + value + "\r\nx-amz-trailer-signature:" + sig + "\r\n\r\n"
}

func TestSignedTrailers(t *testing.T) {
	cr := chunked(signedTrailerBody(false), true, true)
	got, err := io.ReadAll(cr)
	errCode(t, err, "")
	if string(got) != "abc" || cr.trailers["x-amz-checksum-crc32"] != "AAAA" {
		t.Fatalf("%q %v", got, cr.trailers)
	}
	_, err = io.ReadAll(chunked(signedTrailerBody(true), true, true))
	errCode(t, err, "SignatureDoesNotMatch")
	body := strings.Replace(signedTrailerBody(false), "x-amz-trailer-signature:", "x-amz-other:", 1)
	_, err = io.ReadAll(chunked(body, true, true))
	errCode(t, err, "SignatureDoesNotMatch")
}

func TestToS3(t *testing.T) {
	ke := func(kind error) error { return &core.Error{Kind: kind, Msg: "detail"} }
	for _, tc := range []struct {
		err    error
		key    bool
		status int
		code   string
	}{
		{ke(core.ErrNotFound), true, 404, "NoSuchKey"},
		{ke(core.ErrNotFound), false, 404, "NoSuchBucket"},
		{ke(core.ErrForbidden), true, 403, "AccessDenied"},
		{ke(core.ErrUnauthorized), true, 403, "AccessDenied"},
		{ke(core.ErrBlocked), true, 403, "AccessDenied"},
		{ke(core.ErrHeld), true, 503, "SlowDown"},
		{ke(core.ErrInvalid), true, 400, "InvalidArgument"},
		{ke(core.ErrTooLarge), true, 400, "EntityTooLarge"},
		{ke(core.ErrConflict), true, 409, "OperationAborted"},
		{ke(core.ErrIsFolder), true, 409, "OperationAborted"},
		{ke(core.ErrNotFolder), true, 409, "OperationAborted"},
		{ke(core.ErrNotEmpty), true, 409, "OperationAborted"},
		{fmt.Errorf("wrapped: %w", ke(core.ErrForbidden)), true, 403, "AccessDenied"},
		{errNoSuchUpload(), true, 404, "NoSuchUpload"},
	} {
		got := toS3(tc.err, tc.key)
		if got.Status != tc.status || got.Code != tc.code {
			t.Errorf("%v: %+v, want %d %s", tc.err, got, tc.status, tc.code)
		}
	}
	got := toS3(errors.New("pq: password leaked at 10.0.0.1"), true)
	if got.Status != 500 || got.Code != "InternalError" || strings.Contains(got.Message, "password") {
		t.Fatalf("internal details must stay hidden: %+v", got)
	}
}

func TestValidKey(t *testing.T) {
	long := strings.Repeat("a/", 512)
	for key, code := range map[string]string{
		"a":                    "",
		"a/b/":                 "",
		"":                     "InvalidArgument",
		"/":                    "InvalidArgument",
		"/a":                   "InvalidArgument",
		"a//b":                 "InvalidArgument",
		"a/../b":               "InvalidArgument",
		"./a":                  "InvalidArgument",
		"a\x00b":               "InvalidArgument",
		"a\nb":                 "InvalidArgument",
		strings.Repeat("x", 1): "",
		long:                   "",
		long + "x":             "KeyTooLongError",
	} {
		err := validKey(key)
		if code == "" {
			if err != nil {
				t.Errorf("%.20q: %v", key, err)
			}
			continue
		}
		var se *Error
		if !errors.As(err, &se) || se.Code != code {
			t.Errorf("%.20q: %v, want %s", key, err, code)
		}
	}
}

func TestClientIP(t *testing.T) {
	proxy := netip.MustParsePrefix("10.0.0.0/8")
	for name, tc := range map[string]struct {
		remote, xff string
		trusted     []netip.Prefix
		want        string
	}{
		"direct":            {"192.0.2.9:1234", "", nil, "192.0.2.9"},
		"spoofed header":    {"192.0.2.9:1234", "1.1.1.1", nil, "192.0.2.9"},
		"untrusted peer":    {"192.0.2.9:1234", "1.1.1.1", []netip.Prefix{proxy}, "192.0.2.9"},
		"trusted proxy":     {"10.1.1.1:1", "1.1.1.1", []netip.Prefix{proxy}, "1.1.1.1"},
		"last hop counts":   {"10.1.1.1:1", "6.6.6.6, 1.1.1.1", []netip.Prefix{proxy}, "1.1.1.1"},
		"proxy without xff": {"10.1.1.1:1", "", []netip.Prefix{proxy}, "10.1.1.1"},
		"ipv6 peer":         {"[2001:db8::1]:443", "", nil, "2001:db8::1"},
		"mapped ipv4 proxy": {"[::ffff:10.1.1.1]:1", "1.1.1.1", []netip.Prefix{proxy}, "1.1.1.1"},
		"not an ip":         {"unix", "", nil, "unix"},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tc.remote
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := (&Server{TrustedProxies: tc.trusted}).clientIP(r); got != tc.want {
				t.Fatalf("%q, want %q", got, tc.want)
			}
		})
	}
}
