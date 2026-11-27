package ingestpreview

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"sync"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestlist"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"golang.org/x/net/html"
)

type ListRefresher interface {
	RefreshOne(context.Context, string, uint32, uint32, imap.HeaderRow)
}

// ListPageService refreshes one live mailbox page for the preview list endpoint.
type ListPageService interface {
	RefreshPage(context.Context, string, uint32, int) (ingestlist.ListResult, error)
}

var _ ListPageService = (*ingestlist.ListService)(nil)

type listBinding struct {
	refresher ListRefresher
	list      ListPageService
}

var listBindings sync.Map

// Register adds both endpoints to the caller's guarded main mux, including when disabled.
func Register(mux *http.ServeMux, s *Service) {
	mux.HandleFunc("GET /preview", s.handlePreview)
	mux.HandleFunc("GET /preview/inline", s.handleInline)
	mux.HandleFunc("GET /preview/list", s.handleList)
}

// BindList supplies the optional preview hook and the guarded list endpoint.
func BindList(s *Service, refresher ListRefresher, list ListPageService) {
	listBindings.Store(s, listBinding{refresher, list})
}

func previewWithList(s *Service, ctx context.Context, folder string, uid uint32, full bool) (Parsed, uint32, error) {
	b, ok := listBindings.Load(s)
	if !ok || b.(listBinding).refresher == nil || !s.Config.Enabled || s.Factory == nil {
		return s.Preview(ctx, folder, uid, full)
	}
	var meta imap.BodyMetadata
	requestService := *s
	requestService.Factory = func(ctx context.Context) (FetchClient, error) {
		client, err := s.Factory(ctx)
		if err != nil || client == nil {
			return client, err
		}
		return listCaptureClient{FetchClient: client, metadata: &meta}, nil
	}
	parsed, epoch, err := requestService.Preview(ctx, folder, uid, full)
	if err == nil {
		headers := message.ParseSyncHeaders(meta.Raw)
		fields, _ := textproto.NewReader(bufio.NewReader(bytes.NewReader(meta.Raw))).ReadMIMEHeader()
		b.(listBinding).refresher.RefreshOne(ctx, folder, uid, epoch, imap.HeaderRow{UID: uid, Headers: headers, InternalDate: meta.InternalDate, Size: meta.Size, DateHeader: fields.Get("Date")})
	}
	return parsed, epoch, err
}

type listCaptureClient struct {
	FetchClient
	metadata *imap.BodyMetadata
}

func (c listCaptureClient) FetchBodyMetadataWithValidity(ctx context.Context, folder string, uid, epoch uint32) (imap.BodyMetadata, error) {
	meta, err := c.FetchClient.FetchBodyMetadataWithValidity(ctx, folder, uid, epoch)
	if err == nil {
		*c.metadata = meta
	}
	return meta, err
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	if !s.Config.Enabled {
		disabled(w)
		return
	}
	folder := r.URL.Query().Get("folder")
	if folder == "" {
		http.Error(w, "invalid list parameters", 400)
		return
	}
	if _, err := s.folder(folder); err != nil {
		http.Error(w, "unknown folder", 404)
		return
	}
	before := uint32(0)
	if r.URL.Query().Has("before") {
		v, e := strconv.ParseUint(r.URL.Query().Get("before"), 10, 32)
		if e != nil || v == 0 {
			http.Error(w, "invalid list parameters", 400)
			return
		}
		before = uint32(v)
	}
	limit := s.Config.PageLimit
	if r.URL.Query().Has("limit") {
		v, e := strconv.Atoi(r.URL.Query().Get("limit"))
		if e != nil || v < 1 {
			http.Error(w, "invalid list parameters", 400)
			return
		}
		limit = v
		if limit > s.Config.MaxPageLimit {
			limit = s.Config.MaxPageLimit
		}
	}
	binding, ok := listBindings.Load(s)
	if !ok || binding.(listBinding).list == nil {
		http.Error(w, "list unavailable", 503)
		return
	}
	result, err := binding.(listBinding).list.RefreshPage(r.Context(), folder, before, limit)
	if err != nil {
		switch {
		case errors.Is(err, ingestlist.ErrValidityChanged):
			http.Error(w, "mailbox changed; retry list", 409)
		case errors.Is(err, ingestlist.ErrUnknownFolder):
			http.Error(w, "unknown folder", 404)
		case errors.Is(err, ErrDisabled):
			disabled(w)
		default:
			if imap.IsTransientError(err) {
				log.Printf("preview list temporary failure: %v", err)
				http.Error(w, "list temporarily unavailable", 503)
			} else {
				log.Printf("preview list failure: %v", err)
				http.Error(w, "list unavailable", 500)
			}
		}
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(struct {
		Folder      string               `json:"folder"`
		UIDValidity uint32               `json:"uidvalidity"`
		ESStatus    string               `json:"es_status"`
		Items       []ingestlist.ListDoc `json:"items"`
	}{result.Folder, result.UIDValidity, result.ESStatus, result.Items})
}
func (s *Service) handlePreview(w http.ResponseWriter, r *http.Request) {
	setPrivateHeaders(w)
	if !s.Config.Enabled {
		disabled(w)
		return
	}
	folder := r.URL.Query().Get("folder")
	uid, ok := parseUID(r.URL.Query().Get("uid"))
	if folder == "" || !ok || !validBool(r.URL.Query().Get("full")) || !validBool(r.URL.Query().Get("allow_remote")) {
		http.Error(w, "invalid preview parameters", 400)
		return
	}
	p, _, err := previewWithList(s, r.Context(), folder, uid, r.URL.Query().Get("full") == "1")
	if err != nil {
		writeError(w, err)
		return
	}
	htmlBody := SanitizeHTML(p.HTML, folder, uid, r.URL.Query().Get("allow_remote") == "1")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", documentPolicy(r.URL.Query().Get("allow_remote") == "1"))
	_, _ = fmt.Fprint(w, renderDocument(p, htmlBody))
}
func (s *Service) handleInline(w http.ResponseWriter, r *http.Request) {
	setPrivateHeaders(w)
	if !s.Config.Enabled {
		disabled(w)
		return
	}
	folder := r.URL.Query().Get("folder")
	uid, ok := parseUID(r.URL.Query().Get("uid"))
	cid := r.URL.Query().Get("cid")
	if folder == "" || !ok || cid == "" || !validBool(r.URL.Query().Get("full")) {
		http.Error(w, "invalid preview parameters", 400)
		return
	}
	part, err := s.Inline(r.Context(), folder, uid, cid, r.URL.Query().Get("full") == "1")
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", part.ContentType)
	w.Header().Set("Content-Disposition", "inline")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	_, _ = w.Write(part.Data)
}
func disabled(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(503)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "DISABLED"})
}
func parseUID(s string) (uint32, bool) {
	v, e := strconv.ParseUint(s, 10, 32)
	return uint32(v), e == nil && v > 0
}
func validBool(s string) bool { return s == "" || s == "0" || s == "1" }
func writeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrDisabled):
		disabled(w)
	case errors.Is(err, ErrNotFound):
		http.Error(w, "inline part not found", 404)
	case errors.Is(err, ErrUnknownFolder):
		http.Error(w, "unknown folder", 404)
	case errors.Is(err, ErrValidityChanged):
		http.Error(w, "mailbox changed; retry preview", 409)
	default:
		var large *message.TooLargeError
		if errors.As(err, &large) {
			msg := "message exceeds preview size limit"
			if large.CanDownloadFully() {
				msg += "; retry with ?full=1"
			}
			http.Error(w, msg, 413)
			return
		}
		var cause *Failure
		if errors.As(err, &cause) && cause.Transient {
			log.Printf("preview temporary failure: %v", cause.Cause)
			http.Error(w, "preview temporarily unavailable", 503)
			return
		}
		if cause != nil {
			log.Printf("preview internal failure: %v", cause.Cause)
		} else {
			log.Printf("preview unclassified failure: %T", err)
		}
		http.Error(w, "preview unavailable", 500)
	}
}

// documentPolicy follows the reader's sandbox/default-deny approach, but
// permits no scripts at all. Only an explicit allow_remote=1 request expands
// image, media, font and stylesheet sources to HTTP(S); forms, frames, base
// URLs, scripts and connections remain disabled. No script nonce is needed.
func documentPolicy(allowRemote bool) string {
	sources := "'self' data:"
	styles := "'unsafe-inline'"
	if allowRemote {
		sources += " http: https:"
		styles += " http: https:"
	}
	return "sandbox; default-src 'none'; script-src 'none'; style-src " + styles + "; img-src " + sources + "; font-src " + sources + "; media-src " + sources + "; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"
}

// Inline responses cannot execute scripts or load any subresources, even
// when a mail part is mislabeled as an active document.
func setPrivateHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
}

// renderDocument inserts the escaped header into the sanitized document tree,
// avoiding nested html/body documents when the sender supplied a full page.
func renderDocument(p Parsed, sanitized string) string {
	doc, err := html.ParseWithOptions(strings.NewReader(sanitized), html.ParseOptionEnableScripting(false))
	if err != nil {
		return ""
	}
	for node := doc.FirstChild; node != nil; {
		next := node.NextSibling
		if node.Type == html.DoctypeNode {
			doc.RemoveChild(node)
		}
		node = next
	}
	var head, body *html.Node
	var find func(*html.Node)
	find = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if n.Data == "head" {
				head = n
			}
			if n.Data == "body" {
				body = n
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)
	if head != nil {
		title := &html.Node{Type: html.ElementNode, Data: "title"}
		title.AppendChild(&html.Node{Type: html.TextNode, Data: p.Subject})
		head.InsertBefore(title, head.FirstChild)
	}
	if body != nil {
		header := &html.Node{Type: html.ElementNode, Data: "header"}
		list := &html.Node{Type: html.ElementNode, Data: "dl"}
		header.AppendChild(list)
		for _, field := range []struct{ label, value string }{{"Subject", p.Subject}, {"From", p.From}, {"To", p.To}, {"Cc", p.Cc}, {"Date", p.Date}} {
			term := &html.Node{Type: html.ElementNode, Data: "dt"}
			term.AppendChild(&html.Node{Type: html.TextNode, Data: field.label})
			value := &html.Node{Type: html.ElementNode, Data: "dd"}
			value.AppendChild(&html.Node{Type: html.TextNode, Data: field.value})
			list.AppendChild(term)
			list.AppendChild(value)
		}
		body.InsertBefore(header, body.FirstChild)
	}
	var out strings.Builder
	out.WriteString("<!doctype html>")
	if err := html.Render(&out, doc); err != nil {
		return ""
	}
	return out.String()
}
