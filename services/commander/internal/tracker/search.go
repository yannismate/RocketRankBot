package tracker

import (
	"RocketRankBot/services/commander/internal/metrics"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/html"
)

const (
	searchEndpoint = "https://rocket-league.com/ajaxfunctions/searchPlatformUsers.php"
	searchTTL      = 30 * 24 * time.Hour
)

var searchPlatforms = map[string]string{"steam": "1", "playstation": "2", "xbox": "3", "epic": "5"}

type SearchHistory interface {
	WasProfileSearched(ctx context.Context, platform, identifier string) (bool, error)
	RememberProfileSearch(ctx context.Context, platform, identifier string, ttl time.Duration) error
}

func (client *Client) searchMissingProfile(ctx context.Context, platform, identifier string) (_ *Ranks, _ *solution, err error) {
	skipped := false
	defer func() {
		outcome, code := requestOutcome(err), requestErrorCode(err)
		if skipped {
			outcome, code = "skipped", "recent_search"
		}
		metrics.CounterTrackerProfileSearches.WithLabelValues(outcome, code).Inc()
	}()

	key := strings.ToLower(identifier)
	recent, err := client.history.WasProfileSearched(ctx, platform, key)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: check: %w", errSearchStore, err)
	}
	if recent {
		skipped = true
		return nil, nil, ErrNotFound
	}

	// Chrome leaves the previous document in place when a search responds with HTTP 204.
	landing, err := client.getPage(ctx, profileURL)
	if err != nil {
		return nil, landing, err
	}
	_, final, err := parsePage(landing)
	if errors.Is(err, ErrNotFound) {
		return nil, landing, fmt.Errorf("%w: search page not found", errHTTP)
	}
	if err != nil {
		return nil, landing, err
	}
	if !isSearchPage(final) {
		return nil, landing, fmt.Errorf("%w: unexpected search page path", errParsing)
	}

	params := url.Values{"platform": {searchPlatforms[platform]}, "user": {identifier}}
	page, err := client.getPage(ctx, searchEndpoint+"?"+params.Encode())
	if err != nil {
		return nil, page, err
	}
	target, err := searchResult(page, platform, identifier, final)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, page, err
	}

	var ranks *Ranks
	if target != "" {
		page, err = client.getPage(ctx, target)
		if err != nil {
			return nil, page, err
		}
		ranks, err = parseProfile(page)
		if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, errStatsPending) {
			return nil, page, err
		}
	}
	if historyErr := client.history.RememberProfileSearch(ctx, platform, key, searchTTL); historyErr != nil {
		return nil, page, fmt.Errorf("%w: record: %w", errSearchStore, historyErr)
	}

	return ranks, page, err
}

func searchResult(page *solution, platform, identifier string, landing *url.URL) (string, error) {
	if page.Status == http.StatusNoContent {
		return "", ErrNotFound
	}
	doc, final, err := parsePage(page)
	if errors.Is(err, ErrNotFound) {
		return "", fmt.Errorf("%w: search endpoint not found", errHTTP)
	}
	if err != nil {
		return "", err
	}
	if final.String() == landing.String() {
		return "", ErrNotFound
	}
	if final.Path != "/ajaxfunctions/searchPlatformUsers.php" {
		return "", fmt.Errorf("%w: unexpected search response path", errParsing)
	}
	raw := strings.TrimSpace(page.Response)
	if !strings.HasPrefix(raw, "{") {
		raw = ""
		for node := range doc.Descendants() {
			if node.Type == html.ElementNode && node.Data == "pre" {
				raw = nodeText(node)
				break
			}
		}
	}
	var response struct {
		Message string
		Data    *struct {
			Search   string
			Accounts map[string]struct {
				Name       string `json:"display_name"`
				Identifier string `json:"identifier"`
				GarageName string `json:"rlg_username"`
			} `json:"external_accounts"`
		}
	}
	if err := json.Unmarshal([]byte(raw), &response); err != nil {
		return "", fmt.Errorf("%w: decode user search: %w", errParsing, err)
	}
	if response.Message != "success" || response.Data == nil {
		return "", fmt.Errorf("%w: unsuccessful user search", errParsing)
	}
	var match string
	for _, account := range response.Data.Accounts {
		if !strings.EqualFold(account.Name, identifier) && !strings.EqualFold(account.Identifier, identifier) {
			continue
		}
		name := account.Name
		if platform == "steam" {
			name = account.Identifier
		}
		candidate := profileURL + platform + "/" + url.PathEscape(name)
		if account.GarageName != "" && account.GarageName != "." && account.GarageName != ".." {
			candidate = "https://rocket-league.com/player/" + url.PathEscape(account.GarageName) + "/stats"
		} else if name == "" || name == "." || name == ".." {
			return "", fmt.Errorf("%w: matching account has no usable profile name", errParsing)
		}
		if match != "" && match != candidate {
			return "", fmt.Errorf("%w: multiple matching profiles", errParsing)
		}
		match = candidate
	}
	if match == "" {
		return "", ErrNotFound
	}
	if _, err := uuid.Parse(response.Data.Search); err != nil {
		return "", fmt.Errorf("%w: missing or invalid search ID", errParsing)
	}
	return match + "?" + url.Values{"search": {response.Data.Search}}.Encode(), nil
}
