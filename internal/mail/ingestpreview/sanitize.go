package ingestpreview

import (
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// SanitizeHTML rebuilds HTML, dropping active subtrees and event attributes.
// Denied attributes include javascript:, vbscript:, data:text/html URLs and
// styles containing expression( or url(javascript:. Remote HTTP(S) resource
// references (src, href, srcset, background, poster, data, CSS url/import)
// are replaced by a visible placeholder unless the caller explicitly allows
// them for this request. Protocol-relative resources count as remote too.
// Unknown elements and other attributes pass through; this is a drop-list.
func SanitizeHTML(input, folder string, uid uint32, allowRemote bool) string {
	n, err := html.ParseWithOptions(strings.NewReader(input), html.ParseOptionEnableScripting(false))
	if err != nil {
		return ""
	}
	var rebuild func(*html.Node) *html.Node
	rebuild = func(n *html.Node) *html.Node {
		if n.Type == html.ElementNode && isDropped(n.Data) {
			return nil
		}
		if n.Type == html.ElementNode && !allowRemote && hasRemoteReference(n) {
			marker := &html.Node{Type: html.ElementNode, Data: "span", Attr: []html.Attribute{{Key: "data-remote-blocked", Val: "true"}}}
			marker.AppendChild(&html.Node{Type: html.TextNode, Data: "remote content blocked"})
			return marker
		}
		result := &html.Node{Type: n.Type, Data: n.Data, DataAtom: n.DataAtom, Namespace: n.Namespace}
		for _, a := range n.Attr {
			key := strings.ToLower(a.Key)
			if strings.HasPrefix(key, "on") || dangerousAttr(key, a.Val) {
				continue
			}
			switch key {
			case "src", "href", "background", "poster":
				if strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.Val)), "cid:") {
					cid := strings.Trim(strings.TrimSpace(strings.TrimSpace(a.Val)[4:]), "<>")
					a.Val = "/preview/inline?folder=" + url.QueryEscape(folder) + "&uid=" + strconv.FormatUint(uint64(uid), 10) + "&cid=" + url.QueryEscape(cid)
				}
			}
			result.Attr = append(result.Attr, a)
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if clean := rebuild(child); clean != nil {
				result.AppendChild(clean)
			}
		}
		return result
	}
	var out strings.Builder
	if err := html.Render(&out, rebuild(n)); err != nil {
		return ""
	}
	return out.String()
}

func dangerousAttr(k, v string) bool {
	lower := strings.ToLower(strings.TrimSpace(v))
	compact := strings.Map(func(r rune) rune {
		if r <= 32 || r == 127 {
			return -1
		}
		return r
	}, lower)
	switch k {
	case "href", "src", "xlink:href", "formaction", "action", "background", "poster", "data":
		return strings.HasPrefix(compact, "javascript:") || strings.HasPrefix(compact, "vbscript:") || strings.HasPrefix(compact, "data:text/html")
	case "style":
		compact = strings.NewReplacer("\"", "", "'", "").Replace(compact)
		return strings.Contains(compact, "expression(") || strings.Contains(compact, "url(javascript:") || strings.Contains(compact, "url(vbscript:") || strings.Contains(compact, "url(data:text/html")
	}
	return false
}
func isRemote(v string) bool {
	return strings.HasPrefix(v, "http:") || strings.HasPrefix(v, "https:") || strings.HasPrefix(v, "//")
}
func hasRemoteReference(n *html.Node) bool {
	for _, a := range n.Attr {
		v := strings.ToLower(strings.TrimSpace(a.Val))
		switch a.Key {
		case "src", "href", "background", "poster", "data":
			if isRemote(v) {
				return true
			}
		case "style", "srcset":
			if strings.Contains(v, "http:") || strings.Contains(v, "https:") || strings.Contains(v, "//") {
				return true
			}
		}
	}
	if n.Data == "style" {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			v := strings.ToLower(c.Data)
			if strings.Contains(v, "http:") || strings.Contains(v, "https:") || strings.Contains(v, "//") {
				return true
			}
		}
	}
	return false
}
func isDropped(s string) bool {
	switch strings.ToLower(s) {
	case "script", "iframe", "object", "embed", "form":
		return true
	}
	return false
}
