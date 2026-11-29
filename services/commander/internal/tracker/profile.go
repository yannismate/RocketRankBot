package tracker

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

var playlists = map[string]Playlist{
	"#casual": Unranked, "#duel": Ranked1v1, "#doubles": Ranked2v2, "#standard": Ranked3v3,
	"#hoops": Hoops, "#rumble": Rumble, "#dropshot": Dropshot, "#snow-day": Snowday,
	"#tournaments": Tournaments,
}

var divisions = map[string]int{"I": 0, "II": 1, "III": 2, "IV": 3}

var errStatsPending = errors.New("profile ranks are still loading")

func parseProfile(page *solution) (*Ranks, error) {
	doc, final, err := parsePage(page)
	if err != nil {
		return nil, err
	}
	// FlareSolverr reports HTTP 200 even when the browser navigates to the search page.
	if isSearchPage(final) {
		return nil, ErrNotFound
	}
	parts := strings.Split(strings.Trim(final.EscapedPath(), "/"), "/")
	if len(parts) != 3 || !(parts[0] == "stats" || (parts[0] == "player" && parts[2] == "stats")) {
		return nil, fmt.Errorf("%w: unexpected profile path", errParsing)
	}
	return parseRanks(doc)
}

func parsePage(page *solution) (*html.Node, *url.URL, error) {
	switch {
	case page.Status == http.StatusTooManyRequests:
		return nil, nil, ErrRateLimited
	case strings.EqualFold(page.Headers.Get("Cf-Mitigated"), "challenge"):
		return nil, nil, ErrChallenge
	case page.Status == http.StatusNotFound:
		return nil, nil, ErrNotFound
	case page.Status < 200 || page.Status >= 300:
		return nil, nil, fmt.Errorf("%w: provider HTTP %d", errHTTP, page.Status)
	}
	doc, err := html.Parse(strings.NewReader(page.Response))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errParsing, err)
	}
	for node := range doc.Descendants() {
		if node.Type != html.ElementNode || node.Data != "title" {
			continue
		}
		title := strings.ToLower(nodeText(node))
		switch {
		case strings.Contains(title, "rate limited"), strings.Contains(title, "too many requests"), strings.Contains(title, "error 1015"):
			return nil, nil, ErrRateLimited
		case title == "just a moment...", title == "attention required! | cloudflare":
			return nil, nil, ErrChallenge
		}
		break
	}
	final, err := url.Parse(page.URL)
	if err != nil || final.Scheme != "https" || final.Host != "rocket-league.com" {
		return nil, nil, fmt.Errorf("%w: unexpected page origin", errParsing)
	}
	return doc, final, nil
}

func isSearchPage(u *url.URL) bool {
	return path.Clean(u.Path) == "/stats"
}

func parseRanks(doc *html.Node) (*Ranks, error) {
	result := &Ranks{}
	var overview *html.Node
	for node := range doc.Descendants() {
		switch {
		case hasClass(node, "rlg-user-stats") && hasClass(node, "--dummy"):
			return nil, errStatsPending
		case hasClass(node, "update-user-stats"):
			result.DisplayName = attr(node, "data-username")
		case hasClass(node, "rlg-stats-overview"):
			overview = node
		}
	}
	if result.DisplayName == "" || overview == nil {
		return nil, fmt.Errorf("%w: missing player name or rank overview", errParsing)
	}

	seen := make(map[Playlist]bool)
	for card := range overview.Descendants() {
		playlist, known := playlists[attr(card, "href")]
		if card.Data != "a" || !hasClass(card, "rlg-statsrank") || !known {
			continue
		}
		if seen[playlist] {
			return nil, fmt.Errorf("%w: duplicate playlist %q", errParsing, attr(card, "href"))
		}
		rank, err := parseRank(card, playlist)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", errParsing, attr(card, "href"), err)
		}
		seen[playlist] = true
		result.Ranks = append(result.Ranks, rank)
	}
	if len(result.Ranks) == 0 {
		return nil, fmt.Errorf("%w: no supported playlist cards", errParsing)
	}
	return result, nil
}

func parseRank(card *html.Node, playlist Playlist) (*PlayerRank, error) {
	var icon, mmr, tier string
	for node := range card.Descendants() {
		switch {
		case hasClass(node, "rlg-statsrank__icon"):
			icon = attr(node, "src")
		case hasClass(node, "rlg-statsrank__tier"):
			tier = nodeText(node)
		case hasClass(node, "--mmr"):
			for child := range node.Descendants() {
				if child.Type == html.ElementNode && child.Data == "span" {
					mmr = nodeText(child)
					break
				}
			}
		}
	}
	rank, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(path.Base(icon), ".png"), "_light"))
	if err != nil || rank < 0 || rank > 22 {
		return nil, fmt.Errorf("invalid rank icon %q", icon)
	}
	rating, err := strconv.Atoi(strings.ReplaceAll(mmr, ",", ""))
	if err != nil {
		return nil, fmt.Errorf("invalid MMR %q", mmr)
	}
	division := 0
	if rank != 0 {
		_, suffix, found := strings.Cut(tier, "Division ")
		var valid bool
		division, valid = divisions[strings.TrimSpace(suffix)]
		if !found || !valid {
			return nil, fmt.Errorf("invalid division %q", tier)
		}
	}
	return &PlayerRank{Playlist: playlist, Mmr: rating, Rank: rank, Division: division}, nil
}

func attr(node *html.Node, name string) string {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return attribute.Val
		}
	}
	return ""
}

func hasClass(node *html.Node, class string) bool {
	for _, value := range strings.Fields(attr(node, "class")) {
		if value == class {
			return true
		}
	}
	return false
}

func nodeText(node *html.Node) string {
	var text strings.Builder
	for child := range node.Descendants() {
		if child.Type == html.TextNode {
			text.WriteString(child.Data)
		}
	}
	return strings.TrimSpace(text.String())
}
