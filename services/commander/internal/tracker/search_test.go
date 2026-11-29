package tracker

import (
	"RocketRankBot/services/commander/internal/metrics"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testHistory map[string]time.Time

func (h testHistory) WasProfileSearched(_ context.Context, platform, player string) (bool, error) {
	return time.Now().Before(h[platform+":"+player]), nil
}

func (h testHistory) RememberProfileSearch(_ context.Context, platform, player string, ttl time.Duration) error {
	h[platform+":"+player] = time.Now().Add(ttl)
	return nil
}

func TestMissingProfileSearchHistory(t *testing.T) {
	const searchID = "12a34b56-7abc-890a-12bc-ab3a4abc567d"
	skipped := metrics.CounterTrackerProfileSearches.WithLabelValues("skipped", "recent_search")
	destroyed := metrics.CounterTrackerSolverRequests.WithLabelValues("sessions.destroy", "success", "none")
	skippedBefore, destroyedBefore := counterValue(t, skipped), counterValue(t, destroyed)
	var searches atomic.Int32
	var closed atomic.Int32
	var pending atomic.Bool
	var mutex sync.Mutex
	var session string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()
		var req solverRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		write := func(s *solution) {
			if err := json.NewEncoder(w).Encode(map[string]any{"status": "ok", "solution": s}); err != nil {
				t.Error(err)
			}
		}
		switch req.Command {
		case "sessions.destroy":
			if req.Session == "" || req.Session != session {
				t.Errorf("closed unexpected session: %q", req.Session)
			}
			closed.Add(1)
			session = ""
			write(nil)
		case "request.get":
			if req.Session == "" || (session != "" && req.Session != session) {
				t.Errorf("unexpected lookup session: %q, current %q", req.Session, session)
			}
			session = req.Session
			u, err := url.Parse(req.URL)
			if err != nil {
				t.Error(err)
				return
			}
			switch {
			case u.Query().Get("search") == "" && strings.HasPrefix(req.URL, profileURL+"epic/"):
				write(&solution{URL: profileURL, Status: 200})
			case req.URL == profileURL:
				write(&solution{URL: profileURL, Status: 200})
			case u.Path == "/ajaxfunctions/searchPlatformUsers.php":
				if u.Query().Get("platform") != "5" {
					t.Errorf("bad search: %+v", req)
				}
				searches.Add(1)
				switch u.Query().Get("user") {
				case "Viperzly", "viperzly":
					write(&solution{URL: req.URL, Status: 200, Response: `<pre>{"message":"success","data":{"search":"` + searchID + `","external_accounts":{"wrong":{"display_name":"Viperzly2"},"right":{"display_name":"Viperzly","identifier":"abc"}}}}</pre>`})
				case "absent":
					write(&solution{URL: profileURL, Status: 200})
				case "broken":
					write(&solution{URL: req.URL, Status: 200, Response: `<pre>invalid json</pre>`})
				default:
					t.Errorf("unexpected player: %s", u.Query().Get("user"))
				}
			case req.URL == profileURL+"epic/Viperzly?search="+searchID:
				body := profileHTML
				if pending.Load() {
					body = `<div class="rlg-user-stats --dummy"></div>`
				}
				write(&solution{URL: req.URL, Status: 200, Response: body})
			default:
				t.Errorf("unexpected page: %+v", req)
			}
		default:
			t.Errorf("unexpected command: %s", req.Command)
		}
	}))
	defer server.Close()
	history := make(testHistory)
	check := func(client *Client, name string, want error) {
		t.Helper()
		if result, err := client.GetRanks(t.Context(), "epic", name); !errors.Is(err, want) || (want == nil && result == nil) {
			t.Fatalf("%s: ranks=%v err=%v, want %v", name, result, err, want)
		}
	}
	client := New(server.URL, history)
	defer closeTestClient(t, client)
	check(client, "Viperzly", nil)
	if delay := time.Until(history["epic:viperzly"]); delay < searchTTL-time.Second || delay > searchTTL {
		t.Fatalf("wrong search TTL: %s", delay)
	}
	closeTestClient(t, client)
	restarted := New(server.URL, history)
	defer closeTestClient(t, restarted)
	check(restarted, "viperzly", ErrNotFound)
	history["epic:viperzly"] = time.Now().Add(-time.Second)
	pending.Store(true)
	check(restarted, "viperzly", errStatsPending)
	check(restarted, "viperzly", ErrNotFound)
	check(restarted, "absent", ErrNotFound)
	check(restarted, "absent", ErrNotFound)
	check(restarted, "broken", errParsing)
	check(restarted, "broken", errParsing)
	closeTestClient(t, restarted)
	if searches.Load() != 5 || closed.Load() != 2 {
		t.Fatalf("searches=%d session closures=%d, want five and two", searches.Load(), closed.Load())
	}
	if got := counterValue(t, skipped) - skippedBefore; got != 3 {
		t.Errorf("searches skipped by history = %v, want 3", got)
	}
	if got := counterValue(t, destroyed) - destroyedBefore; got != 2 {
		t.Errorf("successful session destroys = %v, want 2", got)
	}
}

func closeTestClient(t *testing.T, client *Client) {
	t.Helper()
	if err := client.Close(); err != nil {
		t.Error(err)
	}
}

func TestRocketLeagueGarageSearchIntegration(t *testing.T) {
	endpoint := os.Getenv("FLARESOLVERR_URL")
	if endpoint == "" {
		t.Skip("set FLARESOLVERR_URL to run live searches")
	}
	client := New(endpoint, make(testHistory))
	defer closeTestClient(t, client)
	ctx, cancel := context.WithTimeout(t.Context(), requestTimeout)
	defer cancel()
	ranks, _, err := client.searchMissingProfile(ctx, "epic", "viperzly")
	if err != nil || ranks == nil || !strings.EqualFold(ranks.DisplayName, "viperzly") {
		t.Fatalf("search result: ranks=%+v err=%v", ranks, err)
	}
	ranks, err = client.GetRanks(t.Context(), "epic", "zzrrb8d716")
	if ranks != nil || !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown player: ranks=%+v err=%v", ranks, err)
	}
	if recent, err := client.history.WasProfileSearched(t.Context(), "epic", "zzrrb8d716"); err != nil || !recent {
		t.Fatalf("unknown player search was not recorded: %v", err)
	}
}
