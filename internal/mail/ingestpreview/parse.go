package ingestpreview

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	gomessage "github.com/emersion/go-message"
	_ "github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
)

// Part contains a decoded inline payload and its MIME content type.
type Part struct {
	CID, ContentType string
	Data             []byte
}

// Parsed is a transient parsed message; only Parts may enter the inline cache.
type Parsed struct {
	Subject, From, To, Cc, Date, MessageID, QQMid, Text, HTML, Note string
	QQEmailID                                                       string
	Parts                                                           []Part
}

// Parse selects body parts with ingest's alternative-last, mixed-concatenate,
// and attachment-skip rules, without invoking ParseMessage or BlobStore.
func Parse(raw []byte, validity, uid uint32) (p Parsed) {
	defer func() {
		if recovered := recover(); recovered != nil {
			p.Note = joinNote(p.Note, fmt.Sprintf("MIME parse panic: %v", recovered))
			p.Text = string(raw)
			p.HTML = "<pre>" + htmlEsc(p.Text) + "</pre>"
		}
	}()
	entity, err := gomessage.Read(bytes.NewReader(raw))
	if err != nil {
		p.Note = err.Error()
	}
	if entity == nil {
		h := message.ParseSyncHeaders(raw)
		p.MessageID, p.QQMid = h.MessageID, h.QQMid
		p.QQEmailID = message.QQEmailID(p.QQMid, p.MessageID, validity, uid)
		p.Text = string(raw)
		p.HTML = "<pre>" + htmlEsc(p.Text) + "</pre>"
		return p
	}
	h := mail.Header{Header: entity.Header}
	p.MessageID, _ = h.MessageID()
	p.QQMid = strings.TrimSpace(h.Get("X-QQ-Mid"))
	p.QQEmailID = message.QQEmailID(p.QQMid, p.MessageID, validity, uid)
	p.Subject, err = h.Subject()
	if err != nil {
		p.Subject = message.DecodeHeader(h.Get("Subject"))
		p.Note = joinNote(p.Note, err.Error())
	}
	p.From = addressText(h, "From")
	p.To = addressText(h, "To")
	p.Cc = addressText(h, "Cc")
	p.Date = h.Get("Date")
	b := walk(entity, 0, &p)
	p.Text, p.HTML = b.text, b.html
	if p.HTML == "" && p.Text == "" && p.Note != "" {
		p.Text = string(raw)
	}
	if p.HTML == "" && p.Text != "" {
		p.HTML = "<pre>" + htmlEsc(p.Text) + "</pre>"
	}
	return p
}

type body struct {
	text, html string
	present    bool
}

// walk follows ingestchain/parse.go: alternative replaces a whole body,
// mixed concatenates in order, and named/attachment/non-text parts are files.
func walk(e *gomessage.Entity, depth int, p *Parsed) body {
	if depth > 32 {
		p.Note = joinNote(p.Note, "MIME nesting exceeds 32")
		return body{}
	}
	ct, params, err := e.Header.ContentType()
	if err != nil {
		p.Note = joinNote(p.Note, err.Error())
	}
	disp, dp, err := e.Header.ContentDisposition()
	if err != nil {
		p.Note = joinNote(p.Note, err.Error())
	}
	name := dp["filename"]
	if name == "" {
		name = params["name"]
	}
	if disp == "attachment" || name != "" || (!strings.HasPrefix(ct, "text/") && !strings.HasPrefix(ct, "multipart/")) {
		data, e2 := io.ReadAll(e.Body)
		if e2 != nil {
			p.Note = joinNote(p.Note, e2.Error())
		}
		cid := strings.Trim(strings.TrimSpace(e.Header.Get("Content-ID")), "<>")
		if cid != "" {
			p.Parts = append(p.Parts, Part{CID: cid, ContentType: ct, Data: data})
		}
		return body{}
	}
	if strings.HasPrefix(ct, "multipart/") {
		mr := e.MultipartReader()
		result := body{}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				p.Note = joinNote(p.Note, err.Error())
				if part == nil {
					break
				}
			}
			current := walk(part, depth+1, p)
			if ct == "multipart/alternative" {
				if current.present {
					result = current
				}
			} else {
				result.present = result.present || current.present
				result.text = joinBody(result.text, current.text)
				result.html = joinBody(result.html, current.html)
			}
		}
		return result
	}
	data, err := io.ReadAll(e.Body)
	if err != nil {
		p.Note = joinNote(p.Note, err.Error())
	}
	if ct == "text/html" {
		return body{html: string(data), present: true}
	}
	return body{text: string(data), present: true}
}
func addressText(h mail.Header, key string) string {
	v, err := h.AddressList(key)
	if err != nil {
		return h.Get(key)
	}
	var s []string
	for _, a := range v {
		s = append(s, a.String())
	}
	return strings.Join(s, ", ")
}
func joinBody(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "\n" + b
}
func htmlEsc(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&#34;")
	return r.Replace(s)
}
func joinNote(a, b string) string {
	if b == "" {
		return a
	}
	if a == "" {
		return b
	}
	return errors.Join(fmt.Errorf("%s", a), fmt.Errorf("%s", b)).Error()
}
