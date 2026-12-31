package inspect_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
)

// exchangeOf is what the ring stores of one exchange with these bodies and headers.
func exchangeOf(t *testing.T, sent, answer string, request, response http.Header) inspect.Exchange {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for name, v := range response {
			w.Header()[name] = v
		}
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	rec := inspect.NewRecorder(inspect.Options{Bodies: true})
	if got := send(t, capturing(t, rec, srv.URL), http.MethodPost, srv.URL, sent, request); got != answer {
		t.Fatalf("the caller read %q, want %q", got, answer)
	}
	return rec.Recent(1)[0]
}

// A credential in a body is masked in the form the body has, whole, whatever its
// type and punctuation, and what is no credential stays. Each stands in a body sent
// and in one answered.
func TestStoredBodyIsMaskedInItsFormat(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"number":             {`{"token":8675309,"n":1}`, `{"token":"***","n":1}`},
		"negative number":    {`{"a":{"api_key": -1.5e9}}`, `{"a":{"api_key": "***"}}`},
		"object":             {`{"credentials":{"user":"u}1","pin":[12,"p]2"]},"n":1}`, `{"credentials":"***","n":1}`},
		"array":              {`{"secrets":["s-1",2,{"x":"s-3"}],"n":[1]}`, `{"secrets":"***","n":[1]}`},
		"no value":           {`{"token":null,"has_key":true,"secret":""}`, `{"token":null,"has_key":true,"secret":""}`},
		"escaped name":       {`{"tok\u0065n":"abc"}`, `{"tok\u0065n":"***"}`},
		"usage":              {`{"max_tokens":100,"completion_tokens_details":{"reasoning_tokens":7}}`, `{"max_tokens":100,"completion_tokens_details":{"reasoning_tokens":7}}`},
		"tokens, no count":   {`{"tokens":{"access_tokens":7,"id":"abc"}}`, `{"tokens":"***"}`},
		"JSON in a string":   {`{"arguments":"{\"password\":1234,\"q\":\"é\"}"}`, `{"arguments":"{\"password\":\"***\",\"q\":\"é\"}"}`},
		"pair in a string":   {`{"cmd":"run\ttoken=a,b now"}`, `{"cmd":"run\ttoken=*** now"}`},
		"event stream":       {"data: {\"token\":42}\n\ndata: {\"n\":1}\n\n", "data: {\"token\":\"***\"}\n\ndata: {\"n\":1}\n\n"},
		"stray quote":        {`5" wide {"token":"abc","n":1}`, `5" wide {"token":"***","n":1}`},
		"cut number":         {`{"n":1,"token":86753`, `{"n":1,"token":"***"`},
		"cut object":         {`{"n":1,"secret":{"a":"b`, `{"n":1,"secret":"***"`},
		"cut nested string":  {`{"arguments":"{\"token\":\"abc`, `{"arguments":"{\"token\":\"***\"`},
		"form":               {"a=1,2&token=x,y;z&b=2", "a=1,2&token=***&b=2"},
		"nested form name":   {"user[code]=x,y&b=2", "user[code]=***&b=2"},
		"path before a form": {"/v1/keys?page=2&code=a;b", "/v1/keys?page=2&code=***"},
		"encoded name":       {"to%6ben%3Fv%231=x&key%23a=y&b%3Fc=2", "to%6ben%3Fv%231=***&key%23a=***&b%3Fc=2"},
		"punctuated name":    {"key?v=x&token#a=y&b?c=2", "key?v=***&token#a=***&b?c=2"},
		"multipart name":     {"--b\r\nContent-Disposition: form-data; name=\"token;v\"\r\n\r\nab\r\n--b--", "--b\r\nContent-Disposition: form-data; name=\"token;v\"\r\n\r\n***\r\n--b--"},
		"address in a form":  {"next=https%3A%2F%2Fh%2F%3Ftoken%3Dx%2Cy&b=2", "next=***&b=2"},
		"XML":                {"<r><SessionToken>a,b</SessionToken><Name>n</Name></r>", "<r><SessionToken>***</SessionToken><Name>n</Name></r>"},
		"XML CDATA":          {"<secret a='1'><![CDATA[a<b]]></secret>", "<secret a='1'>***</secret>"},
		"multipart":          {"--b\r\nContent-Disposition: form-data; name=\"token\"\r\n\r\na b\r\nc\r\n--b\r\nContent-Disposition: form-data; name=\"n\"\r\n\r\nv\r\n--b--", "--b\r\nContent-Disposition: form-data; name=\"token\"\r\n\r\n***\r\n--b\r\nContent-Disposition: form-data; name=\"n\"\r\n\r\nv\r\n--b--"},
		"prose":              {`see https://h/a?token=x,y;z&p=1, token="a \" b", n=1 and auth=Bearer abc.`, `see https://h/a?token=***&p=1, token=***, n=1 and auth=***`},
		"broken address":     {"at https://u:p%zz@h/%zz now", "at https://***@h/%zz now"},
	} {
		t.Run(name, func(t *testing.T) {
			e := exchangeOf(t, c.body, c.body, nil, nil)
			for of, got := range map[string]string{"request": e.RequestBody, "response": e.ResponseBody} {
				if got != c.want {
					t.Errorf("%s body = %s\nwant %s", of, got, c.want)
				}
			}
		})
	}
}

// A parameter of an address in a header reaches to the next &, whatever its value
// holds, in the query and in the fragment, and the rest of the address stays.
func TestStoredAddressHeaderIsMaskedByParameter(t *testing.T) {
	for in, want := range map[string]string{
		"https://h/cb?token=a,b;c&page=2":                                "https://h/cb?token=***&page=2",
		"/cb?page=2&code=a,b":                                            "/cb?page=2&code=***",
		"//u:p@h/cb#access_token=a,b&state=s":                            "//***@h/cb#access_token=***&state=s",
		"https://h/cb;token=a,b?list=1,2":                                "https://h/cb;token=***?list=1,2",
		"https://h/cb?next=%2Fx%3Fsecret%3Da%2Cb":                        "https://h/cb?next=***",
		"https://h/cb?api_key%3Fv=a&token%23v=b&secret%26%3Dv=c&p%3Fq=2": "https://h/cb?api_key%3Fv=***&token%23v=***&secret%26%3Dv=***&p%3Fq=2",
		"https://h/cb?key?v=a&my%2Dtoken%2Fx%3F=b&p=2":                   "https://h/cb?key?v=***&my%2Dtoken%2Fx%3F=***&p=2",
		"https://h/cb#key%3Fv=a&p=2":                                     "https://h/cb#key%3Fv=***&p=2",
		"https://h/#/keys?p=2&code=a":                                    "https://h/#/keys?p=2&code=***",
		"https://h/%zz?token%3Fv=a&page=2":                               "https://h/%zz?token%3Fv=***&page=2",
		"/a%2Fb?q=%2C":                                                   "/a%2Fb?q=%2C",
		"https://h/%zz?token=a,b;c&page=2":                               "https://h/%zz?token=***&page=2",
	} {
		h := http.Header{"Referer": {in}, "Location": {in}, "Content-Location": {in}}
		e := exchangeOf(t, "", "", http.Header{"Referer": {in}}, h)
		for name, got := range map[string][]string{"Referer": e.RequestHeader["Referer"], "Location": e.ResponseHeader["Location"], "Content-Location": e.ResponseHeader["Content-Location"]} {
			if len(got) != 1 || got[0] != want {
				t.Errorf("%s %q is stored as %q, want %q", name, in, got, want)
			}
		}
	}
	e := exchangeOf(t, "", "", http.Header{"X-Next": {`<https://h/?token=a,b;c&p=1>; rel="next"`}}, nil)
	if got := e.RequestHeader["X-Next"]; len(got) != 1 || got[0] != `<https://h/?token=***&p=1>; rel="next"` {
		t.Errorf("X-Next is stored as %q", got)
	}
}

// The complete decoded name of a parameter in a request's own address decides.
func TestRequestAddressIsMaskedByCompleteName(t *testing.T) {
	srv := echo(t, "")
	rec := inspect.NewRecorder(inspect.Options{})
	send(t, capturing(t, rec, srv.URL), http.MethodGet, srv.URL+"/a?api_key%3Fx=1&token%23a=2&secret%3Fpage=3&a%3Fcode%23b=4&page%3Fn=5", "", nil)
	want := srv.URL + "/a?api_key%3Fx=***&token%23a=***&secret%3Fpage=***&a%3Fcode%23b=***&page%3Fn=5"
	if got := rec.Recent(1)[0].URL; got != want {
		t.Errorf("URL = %s\nwant %s", got, want)
	}
}

// A released value is masked whole, as it stands or percent-encoded, before a rule
// for names could take it apart.
func TestReleasedValueIsMaskedWhole(t *testing.T) {
	for _, c := range []struct{ released, body, want string }{
		{"q+/mykey==", "see q+/mykey== there", "see *** there"},
		{"q+/mykey==", "a=1&b=q+/mykey==", "a=1&b=***"},
		{"q+/mykey==", "a=1&b=q%2B%2Fmykey%3D%3D", "a=1&b=***"},
		{"q+/my==", "a=1&q%2B%2Fmy%3D%3D=2", "a=1&***=2"},
		{"a&token=b", "q=a&token=b&p=1", "q=***&p=1"},
		{"p%2Fq", "q=p%2Fq&p=1", "q=***&p=1"},
		{"\xfe\xffbinary", "x \xfe\xffbinary y \xff", "x *** y \uFFFD"},
	} {
		srv := echo(t, c.body)
		rec := inspect.NewRecorder(inspect.Options{Bodies: true, Released: func() secret.Snapshot { return secret.NewSnapshot(secret.Released{Value: secret.NewValue(c.released)}) }})
		send(t, capturing(t, rec, srv.URL), http.MethodPost, srv.URL, c.body, nil)
		if e := rec.Recent(1)[0]; e.RequestBody != c.want || e.ResponseBody != c.want {
			t.Errorf("%q with %q released is stored as %q and %q, want %q", c.body, c.released, e.RequestBody, e.ResponseBody, c.want)
		}
	}
}

// nested is a quoted address within the query of a quoted address, levels deep, with
// inner in the innermost query.
func nested(levels int, inner string) string {
	q := `x"http://a/?` + inner + `"`
	for range levels - 1 {
		q = `x"http://a/?u=` + strings.NewReplacer("%", "%25", `"`, "%22").Replace(q) + `"`
	}
	return q
}

// A server chooses how deep the text it answers is nested, and masking runs before
// the answer is returned: its time must not double with each level. It did where
// nothing in the text was masked, so that each level was read again. The levels are
// added one at a time, so a time that doubles fails at the first level over the limit
// and not after the hours the deepest one would take.
func TestDeeplyNestedTextIsMaskedInTime(t *testing.T) {
	const limit = 5 * time.Second
	for _, inner := range []string{"page=2", "token=deep-1"} {
		for levels := 1; levels <= 40; levels++ {
			value := nested(levels, inner)
			start := time.Now()
			rec := inspect.NewRecorder(inspect.Options{Bodies: true})
			req := httptest.NewRequest(http.MethodPost, "http://a/?u="+url.QueryEscape(value), strings.NewReader(value))
			observed := rec.Observe("k", req)
			_, _ = io.Copy(io.Discard, req.Body)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"X-Note": {value}, "Location": {"/?u=" + url.QueryEscape(value)}}, Body: io.NopCloser(strings.NewReader(value))}
			observed(resp, nil)
			_, _ = io.Copy(io.Discard, resp.Body)
			e := rec.Recent(1)[0]
			if took := time.Since(start); took > limit {
				t.Fatalf("masking %d bytes, %d levels around %s, takes %s, more than %s", len(value), levels, inner, took, limit)
			}
			if e.RequestBody == "" || e.ResponseBody == "" {
				t.Fatalf("no body is stored at %d levels: %+v", levels, e)
			}
			if stored := encoded(t, e); strings.Contains(stored, "deep-1") {
				t.Errorf("the innermost credential is stored at %d levels:\n%s", levels, stored)
			}
		}
	}
}

// At the depth where masking stops looking, a text that could hold a credential is
// masked whole, and a plain one stays.
func TestTextBelowTheDepthLimitIsMaskedWhole(t *testing.T) {
	quoted := func(levels int, s string) string {
		for range levels {
			b, err := json.Marshal(map[string]string{"a": s})
			if err != nil {
				t.Fatal(err)
			}
			s = string(b)
		}
		return s
	}
	for _, c := range []struct{ body, want string }{
		{quoted(4, "n=1 token=t"), quoted(4, "n=1 token=***")},
		{quoted(5, "n=1 token=t"), quoted(5, "***")},
		{quoted(5, "plain, text"), quoted(5, "plain, text")},
	} {
		if e := exchangeOf(t, c.body, c.body, nil, nil); e.RequestBody != c.want || e.ResponseBody != c.want {
			t.Errorf("%s is stored as\n%s and\n%s, want\n%s", c.body, e.RequestBody, e.ResponseBody, c.want)
		}
	}
}
