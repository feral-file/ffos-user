package playercontrol

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// Shared text travels once, independently of the number of works.
// Bind each item to its work before filtering or reordering the playlist.
type titleCardPlan struct {
	Version    int         `json:"version"`
	Exhibition string      `json:"exhibition"`
	QRURL      string      `json:"qrUrl"`
	Items      []titleCard `json:"items"`
}

type titleCard struct {
	Title          string `json:"title"`
	Artists        string `json:"artists"`
	ShowExhibition bool   `json:"showExhibition"`
}

func cardText(data any, key string) string {
	obj, _ := data.(map[string]any)
	s, _ := obj[key].(string)
	return s
}

func trimCardText(s string) string {
	// Match the existing wall's JavaScript trim semantics.
	return strings.TrimFunc(s, func(r rune) bool {
		return r >= '\t' && r <= '\r' || unicode.Is(unicode.Zs, r) || r == '\u2028' || r == '\u2029' || r == '\ufeff'
	})
}

func cardMetadata(raw any) titleCard {
	metadata, _ := raw.(map[string]any)
	people, _ := metadata["artists"].([]any)
	var names []string
	for _, person := range people {
		name, ok := person.(string)
		if !ok {
			name = cardText(person, "name")
		}
		if name != "" {
			names = append(names, name)
		}
	}
	return titleCard{Title: cardText(metadata, "title"), Artists: strings.Join(names, ", ")}
}

func workCard(item map[string]any) titleCard {
	// The first useful manifest wins as a unit. Legacy metadata fills gaps.
	var card titleCard
	for _, key := range []string{"resolvedManifest", "inlineManifest"} {
		manifest, _ := item[key].(map[string]any)
		card = cardMetadata(manifest["metadata"])
		if card.Title != "" || card.Artists != "" {
			break
		}
	}
	if card.Title == "" || card.Artists == "" {
		legacy := cardMetadata(item["metadata"])
		if card.Title == "" {
			card.Title = legacy.Title
		}
		if card.Artists == "" {
			card.Artists = legacy.Artists
		}
	}
	if card.Title == "" {
		card.Title = cardText(item, "title")
	}
	return card
}

func curatedCard(p map[string]any) bool {
	_, note := p["note"].(map[string]any)
	if note || cardText(p, "note") != "" || cardText(p, "curator") != "" {
		return true
	}
	curators, _ := p["curators"].([]any)
	for _, c := range curators {
		if trimCardText(cardText(c, "name")) != "" && cardText(c, "role") != "partner" {
			return true
		}
	}
	return false
}

func cardURL(p map[string]any) string {
	links, _ := p["links"].([]any)
	for _, link := range links {
		raw := strings.Trim(cardText(link, "url"), " \t\r\n")
		// url.Parse splits fragments before checking control bytes.
		if strings.ContainsRune(raw, 0) {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
			continue
		}
		// net/url validates port syntax but accepts values above 65535.
		if port := u.Port(); port != "" {
			if _, err := strconv.ParseUint(port, 10, 16); err != nil {
				continue
			}
		}
		if u.Path == "" {
			u.Path = "/"
		}
		if u.Scheme == "https" && u.Port() == "443" || u.Scheme == "http" && u.Port() == "80" {
			u.Host = strings.TrimSuffix(u.Host, ":"+u.Port())
		}
		// net/url leaves raw query spaces unescaped.
		u.RawQuery = strings.ReplaceAll(u.RawQuery, " ", "%20")
		if s := u.String(); len(s) <= 512 && !strings.ContainsAny(s, " \t\n\r") {
			return s
		}
	}
	return ""
}

func resolveTitleCards(p map[string]any) titleCardPlan {
	items, _ := p["items"].([]any)
	plan := titleCardPlan{Version: 1, QRURL: cardURL(p), Items: make([]titleCard, len(items))}
	heading := trimCardText(cardText(p, "title"))
	shared := len(items) > 1 || curatedCard(p)
	for i, raw := range items {
		item, _ := raw.(map[string]any)
		card := workCard(item)
		scheduled := cardText(item, "displayAt") != "" && heading != trimCardText(card.Title)
		card.ShowExhibition = heading != "" && (shared || scheduled)
		if card.ShowExhibition {
			plan.Exhibition = heading
		}
		plan.Items[i] = card
	}
	return plan
}
