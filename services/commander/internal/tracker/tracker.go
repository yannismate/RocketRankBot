package tracker

import (
	"RocketRankBot/services/commander/internal/metrics"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	profileURL     = "https://rocket-league.com/stats/"
	requestTimeout = 25 * time.Second
	closeTimeout   = 10 * time.Second
)

type Playlist int

const (
	Unranked Playlist = iota
	Ranked1v1
	Ranked2v2
	Ranked3v3
	Hoops
	Rumble
	Dropshot
	Snowday
	Tournaments
	Ranked4v4
	Heatseeker
)

type Ranks struct {
	DisplayName string        `json:"displayName,omitempty"`
	Ranks       []*PlayerRank `json:"ranks,omitempty"`
}

type PlayerRank struct {
	Playlist Playlist `json:"playlist,omitempty"`
	Mmr      int      `json:"mmr,omitempty"`
	Rank     int      `json:"rank,omitempty"`
	Division int      `json:"division,omitempty"`
}

var (
	ErrNotFound    = errors.New("player not found")
	ErrRateLimited = errors.New("rank provider rate limited")
	ErrChallenge   = errors.New("rank provider challenge or access block")
	ErrUnavailable = errors.New("rank lookup temporarily unavailable")
	errTransport   = errors.New("FlareSolverr transport error")
	errSolver      = errors.New("FlareSolverr response error")
	errHTTP        = errors.New("upstream HTTP error")
	errParsing     = errors.New("Rocket League Garage profile parsing error")
	errSessionGone = errors.New("FlareSolverr session does not exist")
	errSessionDead = errors.New("FlareSolverr browser session crashed or disconnected")
	errSearchStore = errors.New("profile search history error")
)

type Client struct {
	endpoint    string
	http        *http.Client
	history     SearchHistory
	slot        chan struct{}
	session     string
	sessionDead bool
	closed      bool
	retryAt     time.Time
	blocked     error
}

type solution struct {
	URL      string
	Status   int
	Headers  http.Header
	Response string
}

func New(endpoint string, history SearchHistory) *Client {
	return &Client{
		endpoint: strings.TrimRight(endpoint, "/") + "/v1",
		http:     &http.Client{Timeout: requestTimeout},
		history:  history,
		slot:     make(chan struct{}, 1),
	}
}

func (client *Client) Close() error {
	// Serialize destruction with lookups so none can reopen the session afterward.
	client.slot <- struct{}{}
	defer func() { <-client.slot }()
	client.closed = true
	if client.session == "" {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	return client.destroySession(ctx)
}

func (client *Client) destroySession(ctx context.Context) error {
	if _, err := client.callSolver(ctx, solverRequest{Command: "sessions.destroy", Session: client.session}); err != nil && !errors.Is(err, errSessionGone) {
		return fmt.Errorf("destroy FlareSolverr session %s: %w", client.session, err)
	}
	client.session = ""
	client.sessionDead = false
	return nil
}

func (client *Client) GetRanks(ctx context.Context, platform, identifier string) (ranks *Ranks, err error) {
	started := time.Now()
	defer func() {
		metrics.HistogramTrackerRequestTime.Observe(time.Since(started).Seconds())
		metrics.CounterTrackerRequests.WithLabelValues(requestOutcome(err), requestErrorCode(err)).Inc()
	}()

	if strings.TrimSpace(identifier) == "" || identifier == "." || identifier == ".." {
		return nil, errors.New("invalid player identifier")
	}
	switch platform {
	case "epic", "steam", "playstation", "xbox":
	case "ps", "psn":
		platform = "playstation"
	case "xbl":
		platform = "xbox"
	default:
		return nil, fmt.Errorf("unsupported Rocket League platform %q", platform)
	}

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	select {
	case client.slot <- struct{}{}:
		defer func() { <-client.slot }()
	case <-ctx.Done():
		return nil, errors.Join(ErrUnavailable, ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	if client.closed {
		return nil, fmt.Errorf("%w: rank client is closed", ErrUnavailable)
	}
	if time.Now().Before(client.retryAt) {
		metrics.CounterTrackerCooldownSkips.WithLabelValues(requestErrorCode(client.blocked)).Inc()
		return nil, fmt.Errorf("%w: retry after %s", client.blocked, client.retryAt.UTC().Format(time.RFC3339))
	}

	if client.sessionDead {
		if err := client.destroySession(ctx); err != nil {
			return nil, errors.Join(ErrUnavailable, err)
		}
	}
	var page *solution
	for attempt := 0; attempt < 2; attempt++ {
		ranks, page, err = client.lookup(ctx, platform, identifier)
		if !errors.Is(err, errSessionDead) {
			break
		}
		client.sessionDead = true
		if cleanupErr := client.destroySession(ctx); cleanupErr != nil {
			return nil, errors.Join(ErrUnavailable, err, cleanupErr)
		}
	}
	switch {
	case err == nil, errors.Is(err, ErrNotFound):
		return ranks, err
	case errors.Is(err, ErrRateLimited), errors.Is(err, ErrChallenge):
		delay := time.Minute
		if page != nil {
			delay = retryDelay(page.Headers.Get("Retry-After"), time.Now())
		}
		client.retryAt = time.Now().Add(delay)
		if errors.Is(err, ErrRateLimited) {
			client.blocked = err
			return nil, err
		}
		client.blocked = errors.Join(ErrUnavailable, err)
	}
	return nil, errors.Join(ErrUnavailable, err)
}

func (client *Client) lookup(ctx context.Context, platform, identifier string) (*Ranks, *solution, error) {
	target := profileURL + platform + "/" + url.PathEscape(identifier)
	page, err := client.getPage(ctx, target)
	var ranks *Ranks
	if err == nil {
		ranks, err = parseProfile(page)
	}
	if errors.Is(err, ErrNotFound) && client.history != nil {
		return client.searchMissingProfile(ctx, platform, identifier)
	}
	return ranks, page, err
}

func (client *Client) getPage(ctx context.Context, target string) (*solution, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	timeout := (time.Until(deadline) * 3 / 4).Milliseconds()
	if timeout < 1 {
		return nil, context.DeadlineExceeded
	}
	if client.session == "" {
		client.session = uuid.NewString()
	}
	return client.callSolver(ctx, solverRequest{Command: "request.get", URL: target, Session: client.session, MaxTimeout: timeout})
}

type solverRequest struct {
	Command    string `json:"cmd"`
	URL        string `json:"url,omitempty"`
	Session    string `json:"session,omitempty"`
	MaxTimeout int64  `json:"maxTimeout,omitempty"`
}

func (client *Client) callSolver(ctx context.Context, request solverRequest) (_ *solution, err error) {
	started := time.Now()
	defer func() {
		metrics.HistogramTrackerSolverRequestTime.WithLabelValues(request.Command).Observe(time.Since(started).Seconds())
		outcome := requestOutcome(err)
		if errors.Is(err, errSessionGone) {
			outcome = "success"
		}
		metrics.CounterTrackerSolverRequests.WithLabelValues(request.Command, outcome, requestErrorCode(err)).Inc()
	}()

	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errTransport, err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errTransport, err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusTooManyRequests {
		return &solution{Headers: res.Header}, ErrRateLimited
	}
	var result struct {
		Status   string
		Message  string
		Solution *solution
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&result); err != nil {
		return nil, fmt.Errorf("%w: FlareSolverr HTTP %d: %w", errSolver, res.StatusCode, err)
	}
	if res.StatusCode != http.StatusOK || result.Status != "ok" {
		message := strings.ToLower(result.Message)
		switch {
		case request.Command == "sessions.destroy" && strings.Contains(message, "the session doesn't exist"):
			return nil, errSessionGone
		case request.Command == "request.get" && browserSessionFailed(message):
			return nil, fmt.Errorf("%w: %s", errSessionDead, result.Message)
		case strings.Contains(message, "captcha detected"), strings.Contains(message, "cloudflare has blocked this request"):
			return nil, ErrChallenge
		case strings.Contains(message, "error solving the challenge. timeout after"):
			return nil, fmt.Errorf("%w: %w: %s", ErrChallenge, context.DeadlineExceeded, result.Message)
		case strings.Contains(message, "timeout after"):
			return nil, fmt.Errorf("%w: %w: %s", errSolver, context.DeadlineExceeded, result.Message)
		default:
			return nil, fmt.Errorf("%w: FlareSolverr HTTP %d: %s", errSolver, res.StatusCode, result.Message)
		}
	}
	if request.Command == "request.get" && result.Solution == nil {
		return nil, fmt.Errorf("%w: missing page solution", errSolver)
	}
	return result.Solution, nil
}

func browserSessionFailed(message string) bool {
	for _, failure := range []string{
		"tab crashed", "session deleted because of page crash", "invalid session id",
		"chrome not reachable", "not connected to devtools", "target window already closed",
		"disconnected: unable to connect to renderer",
	} {
		if strings.Contains(message, "message: "+failure) {
			return true
		}
	}
	return false
}

func retryDelay(header string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseInt(header, 10, 32); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if until, err := http.ParseTime(header); err == nil && until.After(now) {
		return until.Sub(now)
	}
	return time.Minute
}

func requestErrorCode(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrChallenge):
		return "captcha_required"
	case errors.Is(err, ErrRateLimited):
		return "rate_limited"
	case errors.Is(err, errStatsPending):
		return "stats_pending"
	case errors.Is(err, errSessionGone):
		return "already_gone"
	case errors.Is(err, errSessionDead):
		return "session_crashed"
	case errors.Is(err, errSearchStore):
		return "search_history_error"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, errTransport):
		return "transport_error"
	case errors.Is(err, errSolver):
		return "solver_error"
	case errors.Is(err, errHTTP):
		return "http_error"
	case errors.Is(err, errParsing):
		return "parsing_error"
	default:
		return "unavailable"
	}
}

func requestOutcome(err error) string {
	if err != nil {
		return "error"
	}
	return "success"
}
