package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	CounterWebHookNotifications = promauto.NewCounter(prometheus.CounterOpts{
		Name: "commander_webhook_notifications",
		Help: "Number of received valid webhook notifications",
	})
	CounterExecutedCommandsBuiltin = promauto.NewCounter(prometheus.CounterOpts{
		Name: "commander_commands_builtin_total",
		Help: "Number of executed builtin commands",
	})
	CounterExecutedCommandsRank = promauto.NewCounter(prometheus.CounterOpts{
		Name: "commander_commands_rank_total",
		Help: "Number of executed rank commands",
	})
	CounterCachedCommandsRank = promauto.NewCounter(prometheus.CounterOpts{
		Name: "commander_commands_rank_cached",
		Help: "Number of cached rank commands",
	})
	CounterCachedRequestsRank = promauto.NewCounter(prometheus.CounterOpts{
		Name: "commander_requests_rank_cached",
		Help: "Number of cached rank requests",
	})
	HistogramCommandResponseTime = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name: "commander_commands_response_time",
		Help: "Number of cached rank requests",
	}, []string{"type"})
	HistogramTrackerRequestTime = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "commander_tracker_request_duration_seconds",
		Help:    "Duration of rank lookups in seconds, including unsuccessful lookups",
		Buckets: prometheus.ExponentialBuckets(0.1, 2, 12),
	})
	CounterTrackerRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "commander_tracker_requests_total",
		Help: "Number of rank lookups by outcome and error code",
	}, []string{"outcome", "error_code"})
	CounterTrackerSolverRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "commander_tracker_solver_requests_total",
		Help: "Number of FlareSolverr calls by command, outcome and error code",
	}, []string{"command", "outcome", "error_code"})
	HistogramTrackerSolverRequestTime = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "commander_tracker_solver_request_duration_seconds",
		Help:    "Duration of FlareSolverr calls in seconds by command",
		Buckets: prometheus.ExponentialBuckets(0.1, 2, 12),
	}, []string{"command"})
	CounterTrackerProfileSearches = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "commander_tracker_profile_searches_total",
		Help: "Number of missing-profile search flows by outcome and error code",
	}, []string{"outcome", "error_code"})
	CounterTrackerCooldownSkips = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "commander_tracker_cooldown_skips_total",
		Help: "Number of rank lookups skipped during provider cooldown by error code",
	}, []string{"error_code"})
)
