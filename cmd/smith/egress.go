package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/redact"
	"github.com/darkodemic/smith/internal/sandbox"
)

// egressFollowInterval is how often `smith egress log --follow` asks the
// daemon for records newer than the last one it printed.
const egressFollowInterval = 2 * time.Second

func (a *app) egressCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "egress", Short: "See what sandboxes did through the egress proxy"}
	cmd.AddCommand(a.egressLogCommand())
	return cmd
}

func (a *app) egressLogCommand() *cobra.Command {
	var denied, hosts, follow, all bool
	var since string
	var limit int
	cmd := &cobra.Command{
		Use:   "log" + sandboxRefUse,
		Short: "Show which hosts a sandbox reached through the egress proxy and which requests were refused",
		Long: "The records smith-egress wrote to its audit log for one sandbox: every request with the proxy's decision and, for a refusal, the reason,\n" +
			"and for every connection that ended its byte counts and duration. smithd reads the log, so the command needs no access to the file itself.\n" +
			"Without --since the window starts when the sandbox's runtime last started; --all takes everything the log still holds.\n" +
			"The log holds hosts and ports, and for a plain http:// request its method and path; never a header, a query string or a token.",
		Args: optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if all && since != "" {
				return usageError(cmd, fmt.Errorf("--all and --since exclude each other"))
			}
			if follow && (hosts || a.json) {
				return usageError(cmd, fmt.Errorf("--follow prints records as they arrive and goes with neither --hosts nor --json"))
			}
			if limit < 1 || limit > sandbox.MaxEgressLogLimit {
				return usageError(cmd, fmt.Errorf("--limit must be between 1 and %d", sandbox.MaxEgressLogLimit))
			}
			params := controlapi.EgressLogParams{All: all, Denied: denied, Limit: limit}
			if hosts {
				// The destinations cover the whole window; the records
				// are not shown.
				params.Limit = -1
			}
			if since != "" {
				start, err := parseSince(since, time.Now())
				if err != nil {
					return usageError(cmd, err)
				}
				params.Since = start.UTC().Format(time.RFC3339Nano)
			}
			ctx := cmd.Context()
			var err error
			if params.Name, err = a.sandboxRef(ctx, args); err != nil {
				return err
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res sandbox.EgressLog
			if err := cl.call(ctx, controlapi.MethodEgressLog, params, &res, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "egress-log", res)
			}
			u := a.out()
			if hosts {
				a.renderEgressHosts(&res)
			} else {
				a.renderEgressRecords(res.Records, true)
			}
			for _, note := range egressLogNotes(&res, hosts) {
				u.Note(note)
			}
			if !follow {
				return nil
			}
			return a.followEgressLog(ctx, cl, params, &res)
		},
	}
	cmd.Flags().BoolVar(&denied, "denied", false, "only the requests the proxy refused")
	cmd.Flags().StringVar(&since, "since", "", "start of the window: a period back from now (30m, 24h, 7d) or an RFC 3339 time (default: the last start of the sandbox's runtime)")
	cmd.Flags().BoolVar(&all, "all", false, "everything the audit log still holds for the sandbox instead of its last run")
	cmd.Flags().IntVar(&limit, "limit", sandbox.DefaultEgressLogLimit, fmt.Sprintf("how many of the newest records to show (1-%d)", sandbox.MaxEgressLogLimit))
	cmd.Flags().BoolVar(&hosts, "hosts", false, "one row per host and port with its request counts and bytes instead of the records")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep printing new records until interrupted")
	return cmd
}

// parseSince reads the start of a window: a period back from now, as
// parsePeriod reads it, or an RFC 3339 time.
func parseSince(s string, now time.Time) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s)); err == nil {
		return t, nil
	}
	d, err := parsePeriod(s)
	if err != nil {
		return time.Time{}, fmt.Errorf("--since %q is neither a period such as 30m, 24h or 7d nor an RFC 3339 time", s)
	}
	return now.Add(-d), nil
}

// followEgressLog prints the records that arrive after the ones already
// shown, until the context ends. It asks for records newer than the last
// one it printed, so a quiet sandbox costs one small call per interval.
func (a *app) followEgressLog(ctx context.Context, cl *client, params controlapi.EgressLogParams, shown *sandbox.EgressLog) error {
	// Nothing printed yet: start from the daemon's "now" as the records
	// know it, which is the window's own start when there is none.
	after := shown.Since
	if n := len(shown.Records); n > 0 {
		after = shown.Records[n-1].Time
	}
	if after == "" {
		after = time.Now().UTC().Format(time.RFC3339Nano)
	}
	params.Limit = sandbox.MaxEgressLogLimit
	ticker := time.NewTicker(egressFollowInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		params.After = after
		var res sandbox.EgressLog
		if err := cl.call(ctx, controlapi.MethodEgressLog, params, &res, nil, time.Minute); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if n := len(res.Records); n > 0 {
			a.renderEgressRecords(res.Records, false)
			after = res.Records[n-1].Time
		}
	}
}

// renderEgressRecords prints one row per record: a table for the first
// answer, plain lines for the batches follow mode adds under it.
func (a *app) renderEgressRecords(records []egress.Record, header bool) {
	u := a.out()
	if len(records) == 0 {
		if header {
			u.Info("no egress records in this window")
		}
		return
	}
	rows := make([][]string, 0, len(records))
	for _, r := range records {
		in, out, dur := "", "", ""
		if r.Event == egress.EventClose {
			in, out = humanBytes(r.BytesIn), humanBytes(r.BytesOut)
			dur = egressDuration(r.DurationMS)
		}
		rows = append(rows, []string{egressTime(r.Time), egressWhat(r), egressDestination(r.Host, r.Port), r.Reason, in, out, dur})
	}
	st := u.OutStyle()
	paint := func(_, col int, cell string) string {
		if col == 1 {
			return paintEgressWhat(st, cell)
		}
		return cell
	}
	if header {
		u.Table([]string{"TIME", "WHAT", "DESTINATION", "REASON", "IN", "OUT", "DURATION"}, rows, paint)
		return
	}
	for _, r := range records {
		fmt.Fprintln(a.stdout, egressFollowLine(st, r))
	}
}

// egressFollowLine is one record as follow mode prints it: the same
// columns as the table up to the destination, then only what the record
// has, since the widths of rows still to come are not known.
func egressFollowLine(st ui.Style, r egress.Record) string {
	line := fmt.Sprintf("%s  %s  %s", egressTime(r.Time), paintEgressWhat(st, fmt.Sprintf("%-5s", egressWhat(r))), redact.Line(egressDestination(r.Host, r.Port)))
	if r.Reason != "" {
		line += "  " + redact.Line(r.Reason)
	}
	if r.Event == egress.EventClose {
		line += fmt.Sprintf("  in %s  out %s  %s", humanBytes(r.BytesIn), humanBytes(r.BytesOut), egressDuration(r.DurationMS))
	}
	return line
}

// renderEgressHosts prints one row per destination of the window.
func (a *app) renderEgressHosts(res *sandbox.EgressLog) {
	u := a.out()
	if len(res.Destinations) == 0 {
		u.Info("no egress records in this window")
		return
	}
	rows := make([][]string, 0, len(res.Destinations))
	for _, d := range res.Destinations {
		last := d.LastDecision
		if d.LastReason != "" {
			last += " (" + d.LastReason + ")"
		}
		rows = append(rows, []string{egressDestination(d.Host, d.Port), strconv.Itoa(d.Allowed), strconv.Itoa(d.Denied),
			humanBytes(d.BytesIn), humanBytes(d.BytesOut), egressTime(d.LastTime), last})
	}
	st := u.OutStyle()
	u.Table([]string{"DESTINATION", "ALLOWED", "DENIED", "IN", "OUT", "LAST REQUEST", "LAST DECISION"}, rows, func(_, col int, cell string) string {
		switch {
		case col == 2 && cell != "0":
			return st.Red(cell)
		case col == 6 && strings.HasPrefix(cell, egress.DecisionDeny):
			return st.Red(cell)
		}
		return cell
	})
}

// egressLogNotes are the lines under the table: what was left out and why.
func egressLogNotes(res *sandbox.EgressLog, hosts bool) []string {
	var notes []string
	if res.Truncated && !hosts {
		notes = append(notes, fmt.Sprintf("showing the newest %d of %d records; --limit, --since and --denied narrow the window, --hosts sums all of it up", len(res.Records), res.Matched))
	}
	if len(res.UnreadableFiles) > 0 {
		notes = append(notes, fmt.Sprintf("smithd could not read %d older log file(s) (%s): they were written before the log directory carried the control group, and only root can read them",
			len(res.UnreadableFiles), strings.Join(res.UnreadableFiles, ", ")))
	}
	return notes
}

// egressWhat is the row's kind: the decision of a request, or "close" for
// the record that ends an admitted connection.
func egressWhat(r egress.Record) string {
	if r.Event == egress.EventClose {
		return egress.EventClose
	}
	return r.Decision
}

func paintEgressWhat(st ui.Style, what string) string {
	switch strings.TrimSpace(what) {
	case egress.DecisionDeny:
		return st.Red(what)
	case egress.EventClose:
		return st.Dim(what)
	}
	return what
}

// egressDestination renders host and port; a request the proxy refused
// before it knew the target has neither.
func egressDestination(host string, port int) string {
	switch {
	case host == "":
		return "-"
	case port == 0:
		return host
	}
	return host + ":" + strconv.Itoa(port)
}

// egressTime renders a record's timestamp in local time; one that does not
// parse is shown as it is.
func egressTime(ts string) string {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return ts
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

// egressDuration renders how long a connection lasted.
func egressDuration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", ms)
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}
