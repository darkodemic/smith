package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"
)

// Usage bucket spans (ADR-0026 D6).
const (
	UsageMinute = "minute"
	UsageDay    = "day"
)

// UsageRowCap is the most tokens of one kind a bucket holds, far above any
// real use, so sums over buckets never overflow.
const UsageRowCap int64 = 1e15

// AgentUsage is one bucket of token usage of a sandbox's agent with one
// profile and one model.
type AgentUsage struct {
	Bucket              time.Time `json:"bucket"`
	Span                string    `json:"span"`
	SandboxID           string    `json:"sandbox_id"`
	SandboxName         string    `json:"sandbox_name,omitempty"`
	ProjectID           string    `json:"project_id,omitempty"`
	ProfileID           string    `json:"profile_id,omitempty"`
	Model               string    `json:"model,omitempty"`
	InputTokens         int64     `json:"input_tokens"`
	OutputTokens        int64     `json:"output_tokens"`
	CacheReadTokens     int64     `json:"cache_read_tokens"`
	CacheCreationTokens int64     `json:"cache_creation_tokens"`
	CostUSD             float64   `json:"cost_usd"`
	ActiveSeconds       float64   `json:"active_seconds"`
}

// AddAgentUsage adds the amounts of each row to its bucket. A minute bucket
// starts on its minute, so a day holds at most 1440 of them per sandbox,
// profile and model, and the rollup's sum of capped rows cannot overflow.
func (s *Store) AddAgentUsage(ctx context.Context, rows []AgentUsage) error {
	if len(rows) == 0 {
		return nil
	}
	return s.inTx(ctx, "agent usage", func(tx *sql.Tx) error {
		for _, r := range rows {
			if r.Span == UsageMinute {
				r.Bucket = r.Bucket.Truncate(time.Minute)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO agent_usage (bucket, span, sandbox_id, sandbox_name, project_id, profile_id, model,
				input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, cost_usd, active_seconds) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(bucket, span, sandbox_id, profile_id, model) DO UPDATE SET
				sandbox_name = COALESCE(NULLIF(excluded.sandbox_name, ''), sandbox_name), project_id = COALESCE(NULLIF(excluded.project_id, ''), project_id),
				`+addCapped+`, cost_usd = cost_usd + excluded.cost_usd, active_seconds = active_seconds + excluded.active_seconds`,
				formatTime(r.Bucket.UTC()), r.Span, r.SandboxID, r.SandboxName, r.ProjectID, r.ProfileID, r.Model,
				min(r.InputTokens, UsageRowCap), min(r.OutputTokens, UsageRowCap), min(r.CacheReadTokens, UsageRowCap), min(r.CacheCreationTokens, UsageRowCap),
				r.CostUSD, r.ActiveSeconds); err != nil {
				return wrap(err, "agent usage")
			}
		}
		return nil
	})
}

// addCapped adds a bucket's tokens to the stored ones, up to UsageRowCap
// (a test holds the two equal).
const addCapped = `input_tokens = MIN(input_tokens + excluded.input_tokens, 1000000000000000),
	output_tokens = MIN(output_tokens + excluded.output_tokens, 1000000000000000),
	cache_read_tokens = MIN(cache_read_tokens + excluded.cache_read_tokens, 1000000000000000),
	cache_creation_tokens = MIN(cache_creation_tokens + excluded.cache_creation_tokens, 1000000000000000)`

// AgentUsageTotal is the usage of one group over a period.
type AgentUsageTotal struct {
	Key                 string  `json:"key"`
	Name                string  `json:"name,omitempty"`
	InputTokens         int64   `json:"input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens"`
	CostUSD             float64 `json:"cost_usd,omitempty"`
	ActiveSeconds       float64 `json:"active_seconds"`
}

// usageGroups maps a grouping to its column and the column a name comes
// from.
var usageGroups = map[string][2]string{
	"profile": {"profile_id", "profile_id"},
	"project": {"project_id", "project_id"},
	"model":   {"model", "model"},
	"sandbox": {"sandbox_id", "sandbox_name"},
}

// AgentUsageHistory sums the usage since a moment, grouped by profile,
// project, model or sandbox; the biggest consumer comes first. Day buckets
// count whole: the day the period starts in is part of it.
func (s *Store) AgentUsageHistory(ctx context.Context, since time.Time, by string) ([]AgentUsageTotal, error) {
	g, ok := usageGroups[by]
	if !ok {
		g = usageGroups["profile"]
	}
	since = since.UTC().Truncate(time.Minute)
	day := time.Date(since.Year(), since.Month(), since.Day(), 0, 0, 0, 0, time.UTC)
	// TOTAL sums as a float and never fails on overflow, as SUM would.
	rows, err := s.db.QueryContext(ctx, `SELECT `+g[0]+`, MAX(`+g[1]+`), TOTAL(input_tokens), TOTAL(output_tokens), TOTAL(cache_read_tokens), TOTAL(cache_creation_tokens),
		TOTAL(cost_usd), TOTAL(active_seconds) FROM agent_usage WHERE (span = 'minute' AND bucket >= ?) OR (span = 'day' AND bucket >= ?) GROUP BY `+g[0]+`
		ORDER BY TOTAL(input_tokens) + TOTAL(output_tokens) + TOTAL(cache_read_tokens) + TOTAL(cache_creation_tokens) DESC`, formatTime(since), formatTime(day))
	if err != nil {
		return nil, wrap(err, "agent usage")
	}
	defer func() { _ = rows.Close() }()
	var out []AgentUsageTotal
	for rows.Next() {
		var t AgentUsageTotal
		var in, outT, cacheRead, cacheCreation float64
		if err := rows.Scan(&t.Key, &t.Name, &in, &outT, &cacheRead, &cacheCreation, &t.CostUSD, &t.ActiveSeconds); err != nil {
			return nil, wrap(err, "agent usage")
		}
		t.InputTokens, t.OutputTokens, t.CacheReadTokens, t.CacheCreationTokens = tokenCount(in), tokenCount(outT), tokenCount(cacheRead), tokenCount(cacheCreation)
		out = append(out, t)
	}
	return out, wrap(rows.Err(), "agent usage")
}

// tokenCount turns a float sum back into a count, saturating where an int64
// ends.
func tokenCount(f float64) int64 {
	if f >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(f)
}

// RollupAgentUsage folds the minute buckets older than before into day
// buckets and returns how many minute rows it folded.
func (s *Store) RollupAgentUsage(ctx context.Context, before time.Time) (int64, error) {
	var n int64
	err := s.inTx(ctx, "agent usage rollup", func(tx *sql.Tx) error {
		cut := formatTime(before.UTC().Truncate(time.Minute))
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_usage (bucket, span, sandbox_id, sandbox_name, project_id, profile_id, model,
			input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, cost_usd, active_seconds)
			SELECT substr(bucket, 1, 10) || 'T00:00:00Z', 'day', sandbox_id, MAX(sandbox_name), MAX(project_id), profile_id, model,
			SUM(input_tokens), SUM(output_tokens), SUM(cache_read_tokens), SUM(cache_creation_tokens), SUM(cost_usd), SUM(active_seconds)
			FROM agent_usage WHERE span = 'minute' AND bucket < ? GROUP BY substr(bucket, 1, 10), sandbox_id, profile_id, model
			ON CONFLICT(bucket, span, sandbox_id, profile_id, model) DO UPDATE SET
			`+addCapped+`, cost_usd = cost_usd + excluded.cost_usd, active_seconds = active_seconds + excluded.active_seconds`, cut); err != nil {
			return wrap(err, "agent usage rollup")
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM agent_usage WHERE span = 'minute' AND bucket < ?`, cut)
		if err != nil {
			return wrap(err, "agent usage rollup")
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}

// LatestAgentModel is the model a sandbox's agent last reported tokens for
// since a moment, "" when it reported none; the model rotation weighs a
// per-model window by (ADR-0026 D8).
func (s *Store) LatestAgentModel(ctx context.Context, sandboxID string, since time.Time) (string, error) {
	var model string
	err := s.db.QueryRowContext(ctx, `SELECT model FROM agent_usage WHERE sandbox_id = ? AND span = 'minute' AND bucket >= ? AND model NOT IN ('', 'other')
		ORDER BY bucket DESC, output_tokens DESC LIMIT 1`, sandboxID, formatTime(since.UTC().Truncate(time.Minute))).Scan(&model)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return model, wrap(err, "agent usage of sandbox "+sandboxID)
}
