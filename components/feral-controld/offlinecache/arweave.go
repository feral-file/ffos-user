package offlinecache

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/feral-file/ffos-user/components/feral-controld/arweave"
	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// The arweave half of the device-local materializer. See devicelocal.go for
// the machinery; this file is only how one verified transaction becomes the
// resources replay serves.
//
// A transaction is one document, so there is one blob and one or two URLs, as
// for web3. Unlike web3 the host is a function of the transaction id alone,
// so the origin root is this work's own and may be stored as an alias when
// the entry carries a query: no sibling work shares the origin (web3's
// collision, round 3 F-B, cannot happen here).
//
// The content type is the transaction's own Content-Type tag where it has
// one (arweave.ContentTypeFromTags: signed by the owner, verified with the
// header), else text/html.
func arweaveResources(a contentpath.ArweaveTx, source string, work *arweave.Work, freshUntil time.Time) ([]Resource, map[string][]byte, error) {
	if work == nil || len(work.Body) == 0 {
		return nil, nil, fmt.Errorf("%w: the transaction returned an empty body", arweave.ErrNotFound)
	}
	sum := sha256.Sum256(work.Body)
	sha := hex.EncodeToString(sum[:])
	blobs := map[string][]byte{sha: work.Body}
	contentType := work.ContentType
	if contentType == "" {
		contentType = "text/html"
	}
	entry := arweaveEntryURL(a, source)
	urls := []string{entry}
	if root := a.Origin() + "/"; entry != root {
		urls = append(urls, root)
	}
	resources := make([]Resource, 0, len(urls))
	for _, u := range urls {
		resources = append(resources, Resource{
			URL:                  u,
			Status:               200,
			SHA256:               sha,
			ContentType:          contentType,
			Headers:              map[string]string{"Access-Control-Allow-Origin": "*"},
			BrowserPolicyVersion: deviceLocalBrowserPolicyVersion,
			HeaderFields: []HeaderField{
				{Name: "Access-Control-Allow-Origin", Value: "*"},
				{Name: "Content-Type", Value: contentType},
			},
			FreshUntil: freshUntil,
		})
	}
	return resources, blobs, nil
}

// arweaveEntryURL is the entry as Chromium requests it, fragment dropped and
// the query spelled the WHATWG way (see browserEntryURL).
func arweaveEntryURL(a contentpath.ArweaveTx, source string) string {
	entry := entryURL(source)
	rest, ok := strings.CutPrefix(entry, a.Origin()+"/")
	if !ok {
		return entry
	}
	if _, query, has := strings.Cut(rest, "?"); has {
		return a.Origin() + "/?" + whatwgEscape(query, true)
	}
	return a.Origin() + "/"
}
