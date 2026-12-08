package cloudcred

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Algorithm is the SigV4 signing algorithm name.
const Algorithm = "AWS4-HMAC-SHA256"

// BedrockService is the SigV4 service name of the Bedrock runtime.
const BedrockService = "bedrock"

// MaxSkew is how far a signed request's X-Amz-Date may be from the fake's clock.
const MaxSkew = 5 * time.Minute

const amzDate = "20060102T150405Z"

// Sign adds SigV4 headers (X-Amz-Date, X-Amz-Security-Token when c has a session
// token, Authorization) to r for body, as the AWS signer does for a service other
// than S3: host, x-amz-* and content-type headers signed, the body's SHA-256 in the
// canonical request. A test uses it to build a request the fake Bedrock accepts and
// then to break it.
func Sign(r *http.Request, body []byte, c Credentials, region, service string, now time.Time) {
	date := now.UTC().Format(amzDate)
	r.Header.Set("X-Amz-Date", date)
	signed := []string{"host", "x-amz-date"}
	if c.SessionToken != "" {
		r.Header.Set("X-Amz-Security-Token", c.SessionToken)
		signed = append(signed, "x-amz-security-token")
	}
	if r.Header.Get("Content-Type") != "" {
		signed = append(signed, "content-type")
	}
	slices.Sort(signed)
	scope := date[:8] + "/" + region + "/" + service + "/aws4_request"
	sig := signature(r, body, signed, date, scope, c.SecretAccessKey, region, service)
	r.Header.Set("Authorization", fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		Algorithm, c.AccessKeyID, scope, strings.Join(signed, ";"), sig))
}

// errUnknownKey is a well-formed signature by an access key the fake did not issue.
var errUnknownKey = errors.New("the access key was not issued by cloudcred")

// verify checks r's SigV4 signature over body against c, for region and service at
// now: the scope, the date and its skew, the signed headers (host, x-amz-date and
// the session token must be among them) and the signature itself.
func verify(r *http.Request, body []byte, c Credentials, region, service string, now time.Time) error {
	rest, ok := strings.CutPrefix(r.Header.Get("Authorization"), Algorithm+" ")
	if !ok {
		return fmt.Errorf("the Authorization header is not %s", Algorithm)
	}
	fields := map[string]string{}
	for _, f := range strings.Split(rest, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(f), "=")
		fields[k] = v
	}
	cred := strings.Split(fields["Credential"], "/")
	if len(cred) != 5 {
		return fmt.Errorf("credential %q is not key/date/region/service/aws4_request", fields["Credential"])
	}
	date := r.Header.Get("X-Amz-Date")
	at, err := time.Parse(amzDate, date)
	if err != nil {
		return fmt.Errorf("X-Amz-Date %q: %v", date, err)
	}
	if d := now.Sub(at); d > MaxSkew || d < -MaxSkew {
		return fmt.Errorf("X-Amz-Date %s is more than %s from %s", date, MaxSkew, now.UTC().Format(amzDate))
	}
	if cred[0] != c.AccessKeyID {
		return errUnknownKey
	}
	if want := []string{c.AccessKeyID, date[:8], region, service, "aws4_request"}; !slices.Equal(cred, want) {
		return fmt.Errorf("credential scope %s, want %s", strings.Join(cred[1:], "/"), strings.Join(want[1:], "/"))
	}
	signed := strings.Split(fields["SignedHeaders"], ";")
	need := []string{"host", "x-amz-date"}
	if c.SessionToken != "" {
		if r.Header.Get("X-Amz-Security-Token") != c.SessionToken {
			return errors.New("X-Amz-Security-Token is not the issued session token")
		}
		need = append(need, "x-amz-security-token")
	}
	for _, h := range need {
		if !slices.Contains(signed, h) {
			return fmt.Errorf("SignedHeaders %q does not sign %s", fields["SignedHeaders"], h)
		}
	}
	if !slices.IsSorted(signed) {
		return fmt.Errorf("SignedHeaders %q is not sorted", fields["SignedHeaders"])
	}
	want := signature(r, body, signed, date, strings.Join(cred[1:], "/"), c.SecretAccessKey, region, service)
	if !hmac.Equal([]byte(want), []byte(fields["Signature"])) {
		return errors.New("the signature does not match the request")
	}
	return nil
}

// signature is SigV4's signature: the HMAC chain's key over the string to sign, which
// hashes the canonical request.
func signature(r *http.Request, body []byte, signed []string, date, scope, secret, region, service string) string {
	var canon strings.Builder
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canon.WriteString(r.Method + "\n" + escape(path, true) + "\n" + canonicalQuery(r.URL.RawQuery) + "\n")
	for _, h := range signed {
		v := strings.Join(r.Header.Values(h), ",")
		if h == "host" {
			v = r.Host
			if v == "" {
				v = r.URL.Host
			}
		}
		canon.WriteString(h + ":" + strings.Join(strings.Fields(v), " ") + "\n")
	}
	canon.WriteString("\n" + strings.Join(signed, ";") + "\n" + hexSum(body))
	toSign := Algorithm + "\n" + date + "\n" + scope + "\n" + hexSum([]byte(canon.String()))
	key := mac([]byte("AWS4"+secret), date[:8])
	for _, part := range []string{region, service, "aws4_request"} {
		key = mac(key, part)
	}
	return hex.EncodeToString(mac(key, toSign))
}

func mac(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func hexSum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// canonicalQuery sorts the query by name and then value, each SigV4-escaped.
func canonicalQuery(raw string) string {
	q, _ := url.ParseQuery(raw)
	var pairs []string
	for k, vs := range q {
		for _, v := range vs {
			pairs = append(pairs, escape(k, false)+"="+escape(v, false))
		}
	}
	slices.Sort(pairs)
	return strings.Join(pairs, "&")
}

// escape percent-encodes every byte but the unreserved ones (and '/' when keepSlash),
// as SigV4 does; applied to an already escaped path it encodes it a second time, as
// the AWS signer does for every service but S3.
func escape(s string, keepSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '~' || keepSlash && c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// bedrockError answers as the Bedrock runtime does: a status, x-amzn-ErrorType and a
// JSON message.
func bedrockError(w http.ResponseWriter, status int, kind, msg string) {
	w.Header().Set("x-amzn-ErrorType", kind)
	writeJSON(w, status, map[string]string{"message": "cloudcred: " + msg})
}

// bedrock is InvokeModelWithResponseStream: a request signed by the issued
// credentials for the server's region and service bedrock, with an Anthropic
// Messages body, gets the scripted reply as eventstream chunk frames.
func (s *Server) bedrock(w http.ResponseWriter, r *http.Request) {
	s.count(Bedrock)
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		bedrockError(w, http.StatusBadRequest, "ValidationException", err.Error())
		return
	}
	if err := verify(r, body, s.creds, s.opts.Region, BedrockService, time.Now()); errors.Is(err, errUnknownKey) {
		bedrockError(w, http.StatusForbidden, "UnrecognizedClientException", err.Error())
		return
	} else if err != nil {
		bedrockError(w, http.StatusForbidden, "InvalidSignatureException", err.Error())
		return
	}
	var req struct {
		Version  string            `json:"anthropic_version"`
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Version == "" || len(req.Messages) == 0 {
		bedrockError(w, http.StatusBadRequest, "ValidationException", "want an Anthropic Messages body with anthropic_version and messages")
		return
	}
	w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
	w.WriteHeader(http.StatusOK)
	for _, ev := range s.reply(r.PathValue("model")) {
		chunk, _ := json.Marshal(ev)
		payload, _ := json.Marshal(map[string][]byte{"bytes": chunk})
		_, _ = w.Write(Frame([][2]string{{":event-type", "chunk"}, {":content-type", "application/json"}, {":message-type", "event"}}, payload))
	}
}

// reply is the scripted Anthropic Messages stream of the reply text.
func (s *Server) reply(model string) []map[string]any {
	return []map[string]any{
		{"type": "message_start", "message": map[string]any{
			"id": "msg_cloudcred", "type": "message", "role": "assistant", "model": model,
			"content": []any{}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0},
		}},
		{"type": "content_block_start", "index": 0, "content_block": map[string]string{"type": "text", "text": ""}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]string{"type": "text_delta", "text": s.opts.Reply}},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": 1}},
		{"type": "message_stop"},
	}
}

// Frame encodes one vnd.amazon.eventstream message with string-valued headers: the
// prelude (total and header lengths) and its CRC-32, the headers, the payload and
// the message CRC-32, all big-endian.
func Frame(headers [][2]string, payload []byte) []byte {
	var h bytes.Buffer
	for _, kv := range headers {
		h.WriteByte(byte(len(kv[0])))
		h.WriteString(kv[0])
		h.WriteByte(7) // string
		_ = binary.Write(&h, binary.BigEndian, uint16(len(kv[1])))
		h.WriteString(kv[1])
	}
	total := 12 + h.Len() + len(payload) + 4
	b := make([]byte, 0, total)
	b = binary.BigEndian.AppendUint32(b, uint32(total))
	b = binary.BigEndian.AppendUint32(b, uint32(h.Len()))
	b = binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
	b = append(append(b, h.Bytes()...), payload...)
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
}
