package bot

import (
	"RocketRankBot/services/commander/internal/db"
	"RocketRankBot/services/commander/internal/tracker"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type rankCache struct {
	db.CacheDB
	cached *tracker.Ranks
}

func (cache *rankCache) FindCachedRank(context.Context, db.RLPlatform, string) (*tracker.Ranks, bool, error) {
	return cache.cached, cache.cached != nil, nil
}

func TestRankMessageWhenProviderUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client := tracker.New(server.URL, nil)
	for _, check := range []struct {
		name   string
		cached *tracker.Ranks
		want   string
	}{
		{"uncached", nil, messageRateLimited},
		{"cached", &tracker.Ranks{DisplayName: "Player"}, "Player"},
	} {
		t.Run(check.name, func(t *testing.T) {
			instance := &bot{tracker: client, cacheDB: &rankCache{cached: check.cached}}
			if got := instance.getRankMessage(context.Background(), db.RLPlatformEpic, "player", "$(name)"); got != check.want {
				t.Fatalf("message = %q, want %q", got, check.want)
			}
		})
	}
}

func TestRankTimeoutLeavesReplyTime(t *testing.T) {
	started := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if _, err := io.Copy(io.Discard, req.Body); err != nil {
			t.Error(err)
			return
		}
		started <- struct{}{}
		<-req.Context().Done()
	}))
	defer server.Close()
	client := tracker.New(server.URL, nil)
	instance := &bot{tracker: client, cacheDB: &rankCache{}}
	ctx, cancel := context.WithTimeout(context.Background(), 2200*time.Millisecond)
	defer cancel()
	if got := instance.getRankMessage(ctx, db.RLPlatformEpic, "player", "$(name)"); got != messageRateLimited {
		t.Fatalf("message = %q", got)
	}
	select {
	case <-started:
	default:
		t.Fatal("expected rank lookup to reach FlareSolverr")
	}
	deadline, _ := ctx.Deadline()
	if ctx.Err() != nil || time.Until(deadline) < time.Second {
		t.Fatal("rank request consumed the time needed to send a reply")
	}
}
