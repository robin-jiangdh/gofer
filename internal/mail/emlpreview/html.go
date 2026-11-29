package emlpreview

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/mail/ingestpreview"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// DocumentPolicy is Stage 4a's default-blocked document policy, byte for byte.
const DocumentPolicy = "sandbox; default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; media-src 'self' data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"

// FilePolicy follows mail_file_response.go's sandbox policy for sender files.
const FilePolicy = "default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; frame-ancestors 'self'; sandbox"

// sanitizedBody always blocks remote resources. Stage 5 has no allow argument.
func sanitizedBody(input string) string {
	clean := ingestpreview.SanitizeHTML(input, "", 0, false)
	doc, _ := html.Parse(strings.NewReader(clean))
	visit(doc, func(n *html.Node) {
		for i, a := range n.Attr {
			switch a.Key {
			case "src", "href", "background", "poster":
				u, e := url.Parse(a.Val)
				if e == nil && u.Path == "/preview/inline" && u.Query().Get("folder") == "" && u.Query().Get("uid") == "0" {
					n.Attr[i].Val = "./inline/" + url.PathEscape(u.Query().Get("cid"))
				}
			}
		}
	})
	var b strings.Builder
	_ = html.Render(&b, doc)
	return b.String()
}
func visit(n *html.Node, f func(*html.Node)) {
	f(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		visit(c, f)
	}
}
func element(tag, text string) *html.Node {
	n := &html.Node{Type: html.ElementNode, Data: tag, DataAtom: atom.Lookup([]byte(tag))}
	if text != "" {
		n.AppendChild(&html.Node{Type: html.TextNode, Data: text})
	}
	return n
}
func link(href, text string) *html.Node {
	n := element("a", text)
	n.Attr = []html.Attribute{{Key: "href", Val: href}}
	return n
}
func render(m Manifest, body string) string {
	doc, _ := html.Parse(strings.NewReader(body))
	visit(doc, func(n *html.Node) {
		if n.Type != html.ElementNode {
			return
		}
		if n.Data == "head" {
			n.InsertBefore(element("title", m.Subject), n.FirstChild)
		}
		if n.Data != "body" {
			return
		}
		header := element("header", "")
		list := element("dl", "")
		header.AppendChild(list)
		for _, f := range [][2]string{{"Subject", m.Subject}, {"From", m.From}, {"Date", m.Date}, {"Message-ID", m.MessageID}, {"QQEmailID", m.QQEmailID}} {
			list.AppendChild(element("dt", f[0]))
			list.AppendChild(element("dd", f[1]))
		}
		if m.Note != "" {
			header.AppendChild(element("p", m.Note))
			header.AppendChild(link("./attachment/source", "Download source .eml"))
		}
		if len(m.Attachments) > 0 {
			ul := element("ul", "")
			for _, a := range m.Attachments {
				li := element("li", "")
				li.AppendChild(link("./attachment/"+strconv.Itoa(a.Index), a.Filename+" ("+strconv.FormatInt(a.Size, 10)+" bytes)"))
				ul.AppendChild(li)
			}
			header.AppendChild(ul)
		}
		n.InsertBefore(header, n.FirstChild)
	})
	var b strings.Builder
	b.WriteString("<!doctype html>")
	_ = html.Render(&b, doc)
	return b.String()
}
