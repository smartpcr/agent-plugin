package inspect_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
		"number":            {`{"token":8675309,"n":1}`, `{"token":"***","n":1}`},
		"negative number":   {`{"a":{"api_key": -1.5e9}}`, `{"a":{"api_key": "***"}}`},
		"object":            {`{"credentials":{"user":"u}1","pin":[12,"p]2"]},"n":1}`, `{"credentials":"***","n":1}`},
		"array":             {`{"secrets":["s-1",2,{"x":"s-3"}],"n":[1]}`, `{"secrets":"***","n":[1]}`},
		"no value":          {`{"token":null,"has_key":true,"secret":""}`, `{"token":null,"has_key":true,"secret":""}`},
		"escaped name":      {`{"tok\u0065n":"abc"}`, `{"tok\u0065n":"***"}`},
		"usage":             {`{"max_tokens":100,"completion_tokens_details":{"reasoning_tokens":7}}`, `{"max_tokens":100,"completion_tokens_details":{"reasoning_tokens":7}}`},
		"tokens, no count":  {`{"tokens":{"access_tokens":7,"id":"abc"}}`, `{"tokens":"***"}`},
		"JSON in a string":  {`{"arguments":"{\"password\":1234,\"q\":\"é\"}"}`, `{"arguments":"{\"password\":\"***\",\"q\":\"é\"}"}`},
		"pair in a string":  {`{"cmd":"run\ttoken=a,b now"}`, `{"cmd":"run\ttoken=*** now"}`},
		"event stream":      {"data: {\"token\":42}\n\ndata: {\"n\":1}\n\n", "data: {\"token\":\"***\"}\n\ndata: {\"n\":1}\n\n"},
		"stray quote":       {`5" wide {"token":"abc","n":1}`, `5" wide {"token":"***","n":1}`},
		"cut number":        {`{"n":1,"token":86753`, `{"n":1,"token":"***"`},
		"cut object":        {`{"n":1,"secret":{"a":"b`, `{"n":1,"secret":"***"`},
		"cut nested string": {`{"arguments":"{\"token\":\"abc`, `{"arguments":"{\"token\":\"***\"`},
		"form":              {"a=1,2&token=x,y;z&b=2", "a=1,2&token=***&b=2"},
		"nested form name":  {"user[code]=x,y&b=2", "user[code]=***&b=2"},
		"address in a form": {"next=https%3A%2F%2Fh%2F%3Ftoken%3Dx%2Cy&b=2", "next=***&b=2"},
		"XML":               {"<r><SessionToken>a,b</SessionToken><Name>n</Name></r>", "<r><SessionToken>***</SessionToken><Name>n</Name></r>"},
		"XML CDATA":         {"<secret a='1'><![CDATA[a<b]]></secret>", "<secret a='1'>***</secret>"},
		"multipart":         {"--b\r\nContent-Disposition: form-data; name=\"token\"\r\n\r\na b\r\nc\r\n--b\r\nContent-Disposition: form-data; name=\"n\"\r\n\r\nv\r\n--b--", "--b\r\nContent-Disposition: form-data; name=\"token\"\r\n\r\n***\r\n--b\r\nContent-Disposition: form-data; name=\"n\"\r\n\r\nv\r\n--b--"},
		"prose":             {`see https://h/a?token=x,y;z&p=1, token="a \" b", n=1 and auth=Bearer abc.`, `see https://h/a?token=***&p=1, token=***, n=1 and auth=***`},
		"broken address":    {"at https://u:p%zz@h/%zz now", "at https://***@h/%zz now"},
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
		"https://h/cb?token=a,b;c&page=2":         "https://h/cb?token=***&page=2",
		"/cb?page=2&code=a,b":                     "/cb?page=2&code=***",
		"//u:p@h/cb#access_token=a,b&state=s":     "//***@h/cb#access_token=***&state=s",
		"https://h/cb;token=a,b?list=1,2":         "https://h/cb;token=***?list=1,2",
		"https://h/cb?next=%2Fx%3Fsecret%3Da%2Cb": "https://h/cb?next=***",
		"/a%2Fb?q=%2C":                            "/a%2Fb?q=%2C",
		"https://h/%zz?token=a,b;c&page=2":        "https://h/%zz?token=***&page=2",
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
