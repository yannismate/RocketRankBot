package tracker

import (
	"RocketRankBot/services/commander/internal/metrics"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

const profileHTML = `
<div class="update-user-stats" data-username="Player &amp; Friend"></div>
<div class="rlg-stats-overview">
  <a href="#casual" class="rlg-statsrank">
    <img class="rlg-statsrank__icon" src="https://content.rocket-league.com/ranks/0_light.png">
    <div class="rlg-statsrank__value --mmr"><svg></svg><span>1,357</span></div>
  </a>
  <a href="#doubles" class="rlg-statsrank">
    <img class="rlg-statsrank__icon" src="https://content.rocket-league.com/ranks/16.png">
    <div class="rlg-statsrank__tier">Champion I &#183; Division II</div>
    <div class="rlg-statsrank__value --mmr"><span>1126</span></div>
    <div class="rlg-statsrank__value --matches"><span>12</span></div>
  </a>
  <a href="#other" class="rlg-statsrank">ignored</a>
</div>
<a href="#doubles" class="rlg-statsrank">not part of the overview</a>`

func TestParseProfile(t *testing.T) {
	tests := []struct {
		name string
		page solution
		want error
	}{
		{"profile", solution{URL: profileURL + "epic/player", Status: 200, Response: profileHTML}, nil},
		{"canonical profile", solution{URL: "https://rocket-league.com/player/player/stats", Status: 200, Response: profileHTML}, nil},
		{"search redirect", solution{URL: profileURL, Status: 200}, ErrNotFound},
		{"captcha HTML", solution{Status: 200, Response: "<title>Just a moment...</title>"}, ErrChallenge},
		{"rate limit HTML", solution{Status: 200, Response: "<title>Error 1015</title>"}, ErrRateLimited},
		{"malformed rank", solution{URL: profileURL + "epic/player", Status: 200, Response: strings.Replace(profileHTML, "Division II", "Division ?", 1)}, errParsing},
		{"missing snapshot", solution{URL: profileURL + "epic/player", Status: 200, Response: `<div class="update-user-stats" data-username="Player"></div><div class="rlg-stats-overview"></div>`}, errParsing},
		{"pending snapshot", solution{URL: profileURL + "epic/player", Status: 200, Response: `<div class="rlg-user-stats --dummy"></div>`}, errStatsPending},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseProfile(&tt.page)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if tt.want != nil {
				if got != nil {
					t.Fatalf("error returned ranks: %+v", got)
				}
				return
			}
			want := &Ranks{DisplayName: "Player & Friend", Ranks: []*PlayerRank{
				{Playlist: Unranked, Mmr: 1357},
				{Playlist: Ranked2v2, Mmr: 1126, Rank: 16, Division: 1},
			}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("parsed %+v, want %+v", got, want)
			}
		})
	}
}

func TestLookupBacksOffAndRecovers(t *testing.T) {
	solver := metrics.CounterTrackerSolverRequests.WithLabelValues("request.get", "error", "rate_limited")
	skipped := metrics.CounterTrackerCooldownSkips.WithLabelValues("rate_limited")
	solverBefore, skippedBefore := counterValue(t, solver), counterValue(t, skipped)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Cmd, URL   string
			MaxTimeout int64
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/v1" || request.Cmd != "request.get" || request.URL != profileURL+"playstation/A%20%2F%20B" || request.MaxTimeout <= 0 {
			t.Errorf("unexpected lookup request: %+v", request)
		}
		switch calls.Add(1) {
		case 2:
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(http.StatusTooManyRequests)
		case 4:
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"status":"error","message":"Error: Error solving the challenge. Timeout after 18.0 seconds."}`)
		default:
			err := json.NewEncoder(w).Encode(map[string]any{"status": "ok", "solution": solution{URL: request.URL, Status: 200, Response: profileHTML}})
			if err != nil {
				t.Error(err)
			}
		}
	}))
	defer server.Close()
	client := New(server.URL, nil)
	check := func(want error) {
		t.Helper()
		result, err := client.GetRanks(t.Context(), "ps", "A / B")
		if !errors.Is(err, want) {
			t.Fatalf("GetRanks error = %v, want %v", err, want)
		}
		if want == ErrChallenge && (!errors.Is(err, ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded)) {
			t.Fatalf("challenge timeout must remain unavailable and preserve its cause: %v", err)
		}
		if want == nil && (result == nil || result.DisplayName != "Player & Friend") {
			t.Fatalf("GetRanks result = %+v", result)
		}
	}
	check(nil)
	check(ErrRateLimited)
	if delay := time.Until(client.retryAt); delay < 89*time.Second || delay > 90*time.Second {
		t.Fatalf("Retry-After ignored: delay %s", delay)
	}
	check(ErrRateLimited)
	client.retryAt = time.Now().Add(-time.Second)
	check(nil)
	check(ErrChallenge)
	check(ErrChallenge)
	client.retryAt = time.Now().Add(-time.Second)
	check(nil)
	if got := calls.Load(); got != 5 {
		t.Fatalf("made %d requests, want 5 (no requests during either cooldown)", got)
	}
	if got := counterValue(t, solver) - solverBefore; got != 1 {
		t.Errorf("rate-limited solver calls = %v, want 1", got)
	}
	if got := counterValue(t, skipped) - skippedBefore; got != 1 {
		t.Errorf("rate-limit cooldown skips = %v, want 1", got)
	}
}

func TestLookupRecoversFromBrowserCrash(t *testing.T) {
	const crash = "Error: Error solving the challenge. Message: tab crashed\n  (Session info: chrome=152.0.7977.82)"
	type step struct {
		command string
		session int
		message string
	}
	for _, tt := range []struct {
		name  string
		steps []step
		want  []error
	}{
		{"reuses replacement across lookups", []step{
			{"request.get", 0, crash}, {"sessions.destroy", 0, ""},
			{"request.get", 1, ""}, {"request.get", 1, ""}, {"sessions.destroy", 1, ""},
		}, []error{nil, nil}},
		{"retries cleanup before opening replacement", []step{
			{"request.get", 0, crash}, {"sessions.destroy", 0, "cleanup unavailable"},
			{"sessions.destroy", 0, "Error: The session doesn't exist."},
			{"request.get", 1, ""}, {"sessions.destroy", 1, ""},
		}, []error{errSessionDead, nil}},
		{"cleans up both crashes without a third attempt", []step{
			{"request.get", 0, crash}, {"sessions.destroy", 0, ""},
			{"request.get", 1, "Message: invalid session id"}, {"sessions.destroy", 1, ""},
		}, []error{errSessionDead}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			var sessions [2]string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req solverRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				index := int(calls.Add(1)) - 1
				if index >= len(tt.steps) {
					t.Errorf("unexpected extra call: %s", req.Command)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				step := tt.steps[index]
				if sessions[step.session] == "" {
					sessions[step.session] = req.Session
				}
				if req.Command != step.command || req.Session == "" || req.Session != sessions[step.session] ||
					(step.session == 1 && req.Session == sessions[0]) {
					t.Errorf("call %d: unexpected command or session: %+v", index, req)
				}
				response := map[string]any{"status": "ok"}
				if step.message != "" {
					w.WriteHeader(http.StatusInternalServerError)
					response["status"], response["message"] = "error", step.message
				} else if req.Command == "request.get" {
					response["solution"] = solution{URL: req.URL, Status: 200, Response: profileHTML}
				}
				if err := json.NewEncoder(w).Encode(response); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			client := New(server.URL, nil)
			for _, want := range tt.want {
				ranks, err := client.GetRanks(t.Context(), "epic", "player")
				if !errors.Is(err, want) || (want == nil && (ranks == nil || ranks.DisplayName != "Player & Friend")) {
					t.Fatalf("GetRanks = (%+v, %v), want error %v", ranks, err, want)
				}
			}
			closeTestClient(t, client)
			if got := int(calls.Load()); got != len(tt.steps) {
				t.Errorf("got %d calls, want %d", got, len(tt.steps))
			}
		})
	}
}

func counterValue(t *testing.T, counter prometheus.Counter) float64 {
	t.Helper()
	var sample dto.Metric
	if err := counter.Write(&sample); err != nil {
		t.Fatal(err)
	}
	return sample.GetCounter().GetValue()
}

func TestRocketLeagueGarageIntegration(t *testing.T) {
	endpoint := os.Getenv("FLARESOLVERR_URL")
	if endpoint == "" {
		t.Skip("set FLARESOLVERR_URL to run live lookups")
	}
	client := New(endpoint, nil)
	defer closeTestClient(t, client)
	for _, player := range []string{"yannismate", "rrb-test-missing-41f2e7", "yannismate"} {
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		start := time.Now()
		result, err := client.GetRanks(ctx, "epic", player)
		cancel()
		if player != "yannismate" {
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("missing player: %v", err)
			}
			t.Logf("missing player correctly reported in %s", time.Since(start))
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if result.DisplayName != player {
			t.Fatalf("wrong player: %q", result.DisplayName)
		}
		found := false
		for _, rank := range result.Ranks {
			if rank.Playlist == Ranked2v2 && rank.Mmr > 0 && rank.Rank > 0 {
				t.Logf("doubles: %+v in %s", *rank, time.Since(start))
				found = true
				break
			}
		}
		if !found {
			t.Fatal("no ranked doubles stats")
		}
	}
}
