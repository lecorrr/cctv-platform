package onvif

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // the WS-Security profile prescribes it
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	maxAnswer = 1 << 20

	// Written out, because simple cameras search the text for these prefixes instead of reading the XML.
	envelope = `<?xml version="1.0" encoding="UTF-8"?>
<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:tds="http://www.onvif.org/ver10/device/wsdl" ` +
		`xmlns:trt="http://www.onvif.org/ver10/media/wsdl" xmlns:tt="http://www.onvif.org/ver10/schema">` +
		`<s:Header>%s</s:Header><s:Body>%s</s:Body></s:Envelope>`

	wss = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-"
	// Not marked with mustUnderstand: some cameras then refuse the questions that need no password.
	security = `<wsse:Security xmlns:wsse="` + wss + `wssecurity-secext-1.0.xsd" xmlns:wsu="` + wss + `wssecurity-utility-1.0.xsd">` +
		`<wsse:UsernameToken><wsse:Username>%s</wsse:Username>` +
		`<wsse:Password Type="` + wss + `username-token-profile-1.0#PasswordDigest">%s</wsse:Password>` +
		`<wsse:Nonce EncodingType="` + wss + `soap-message-security-1.0#Base64Binary">%s</wsse:Nonce>` +
		`<wsu:Created>%s</wsu:Created></wsse:UsernameToken></wsse:Security>`
)

// ErrRefused means that the camera does not accept the user or the password.
var ErrRefused = errors.New("the camera refuses the user or the password")

type fault struct {
	Code    string `xml:"Code>Value"`
	Subcode string `xml:"Code>Subcode>Value"`
	Reason  string `xml:"Reason>Text"`
}

func (f fault) err() error {
	if strings.Contains(f.Subcode, "NotAuthorized") || strings.Contains(f.Subcode, "FailedAuthentication") {
		return ErrRefused
	}
	return fmt.Errorf("the camera answered: %s (%s)", strings.TrimSpace(f.Reason), strings.TrimSpace(f.Subcode))
}

func escape(text string) string {
	var out strings.Builder
	_ = xml.EscapeText(&out, []byte(text)) // a strings.Builder takes everything
	return out.String()
}

// digest is the proof of the password. It is bound to a moment, and a camera refuses one that is far from its clock.
func digest(nonce []byte, created, password string) string {
	h := sha1.New() //nolint:gosec // see above
	h.Write(nonce)
	h.Write([]byte(created + password))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func (d *Device) credentials() string {
	if d.user == "" {
		return ""
	}
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce) // it never fails
	created := time.Now().Add(d.ahead).UTC().Format("2006-01-02T15:04:05.000Z")
	return fmt.Sprintf(security, escape(d.user), digest(nonce, created, d.password), base64.StdEncoding.EncodeToString(nonce), created)
}

// call sends one request and reads the answer into the fields of A.
func call[A any](ctx context.Context, d *Device, service *url.URL, header, body string) (A, error) {
	var answer struct {
		Body struct {
			Fault  *fault
			Answer A `xml:",any"`
		}
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, service.String(), strings.NewReader(fmt.Sprintf(envelope, header, body)))
	if err != nil {
		return answer.Body.Answer, err
	}
	req.Header.Set("Content-Type", "application/soap+xml; charset=utf-8")
	resp, err := d.client.Do(req)
	if err != nil {
		return answer.Body.Answer, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return answer.Body.Answer, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return answer.Body.Answer, ErrRefused
	}
	// A fault comes with the status 400 or 500 and says more than that.
	if err := xml.NewDecoder(bytes.NewReader(data)).Decode(&answer); err != nil {
		return answer.Body.Answer, fmt.Errorf("%s answered %s and no SOAP: %w", service.Host, resp.Status, err)
	}
	if answer.Body.Fault != nil {
		return answer.Body.Answer, answer.Body.Fault.err()
	}
	return answer.Body.Answer, nil
}
