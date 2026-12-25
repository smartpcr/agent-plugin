// Package webhooksender is a GitHub that a test holds (C241): it signs deliveries
// as GitHub does and posts them, and it can send what GitHub would not: a wrong or
// missing signature, the same delivery twice, a body over the receiver's bound.
package webhooksender

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// The headers of a GitHub delivery.
const (
	HeaderSignature = "X-Hub-Signature-256"
	HeaderDelivery  = "X-GitHub-Delivery"
	HeaderEvent     = "X-GitHub-Event"
)

// Sign is the signature of body under secret.
func Sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Signature is how a delivery is signed.
type Signature int

// The signatures.
const (
	// Correct signs the body with the sender's secret.
	Correct Signature = iota
	// Wrong signs it with another secret.
	Wrong
	// Missing sends no signature.
	Missing
)

// Delivery is one request. Zero fields send a signed JSON POST.
type Delivery struct {
	// ID and Event are sent in their headers, which are left out when "".
	ID, Event string
	Body      []byte
	Signature Signature
	// Method is POST when "".
	Method string
	// Header replaces the headers of the same name; an empty list removes one and a
	// longer one repeats it.
	Header http.Header
}

// Oversized is a JSON object of exactly n bytes, which must be at least 8.
func Oversized(n int) []byte {
	return []byte(`{"p":"` + strings.Repeat("x", n-8) + `"}`)
}

// Sender posts to URL with Secret.
type Sender struct {
	URL, Secret string
	// Client is http.DefaultClient when nil.
	Client *http.Client
}

// Reply is what the receiver answered.
type Reply struct {
	Status int
	Header http.Header
	Body   string
}

// Send posts d once.
func (s Sender) Send(ctx context.Context, d Delivery) (Reply, error) {
	method := d.Method
	if method == "" {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, s.URL, bytes.NewReader(d.Body))
	if err != nil {
		return Reply{}, err
	}
	set := func(name, value string) {
		if value != "" {
			req.Header.Set(name, value)
		}
	}
	set("Content-Type", "application/json")
	set("User-Agent", "GitHub-Hookshot/webhooksender")
	set(HeaderDelivery, d.ID)
	set(HeaderEvent, d.Event)
	switch d.Signature {
	case Correct:
		set(HeaderSignature, Sign(s.Secret, d.Body))
	case Wrong:
		set(HeaderSignature, Sign(s.Secret+"-other", d.Body))
	}
	for name, values := range d.Header {
		req.Header[http.CanonicalHeaderKey(name)] = values
	}
	client := s.Client
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return Reply{}, err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return Reply{Status: res.StatusCode, Header: res.Header, Body: string(body)}, err
}

// SendTwice posts d and then the same delivery again, as a redelivery does.
func (s Sender) SendTwice(ctx context.Context, d Delivery) (first, second Reply, err error) {
	if first, err = s.Send(ctx, d); err != nil {
		return first, second, fmt.Errorf("the first delivery: %w", err)
	}
	second, err = s.Send(ctx, d)
	return first, second, err
}
