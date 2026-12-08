package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/acceptance"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/ops"
)

func (a *app) reportCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "report", Short: "Release reports built from recorded evidence"}
	cmd.AddCommand(a.acceptanceReportCommand())
	return cmd
}

func (a *app) acceptanceReportCommand() *cobra.Command {
	var resultsPath, outPath string
	var gate bool
	cmd := &cobra.Command{
		Use:   "acceptance [--results FILE] [--out FILE] [--gate]",
		Short: "Render the acceptance report over the reserved ID space",
		Long: "Every acceptance ID of the handover and the specification streams is reserved in the registry. Results come from the file you pass; an ID without a result is not-tested, and skipped is never a pass.\n" +
			"With --gate the command exits with precondition_failed when any v1 ID is not passing, which is the release condition.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			matrix, err := acceptance.Embedded()
			if err != nil {
				return err
			}
			meta := acceptance.ReportMeta{}
			if resultsPath != "" {
				f, err := os.Open(filepath.Clean(resultsPath))
				if err != nil {
					return ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+resultsPath)
				}
				defer func() { _ = f.Close() }()
				res, err := acceptance.LoadResults(f)
				if err != nil {
					return ops.Coerce(err)
				}
				if err := matrix.Merge(res); err != nil {
					return ops.Coerce(err)
				}
				meta = res.Meta
			}
			var buf bytes.Buffer
			if err := matrix.Render(&buf, meta); err != nil {
				return err
			}
			if outPath != "" {
				if err := os.WriteFile(outPath, buf.Bytes(), 0o644); err != nil {
					return ops.Wrap(ops.CategoryBackend, err, "cannot write "+outPath)
				}
			}
			summary := matrix.Summary("v1")
			blockers := matrix.ReleaseBlockers()
			if a.json {
				if err := cliout.WriteJSON(a.stdout, "acceptance", map[string]any{"summary": summary, "blockers": blockers, "out": outPath}); err != nil {
					return err
				}
			} else if outPath != "" {
				// The report itself is in the file; what is left to say is
				// that it was written, with the tally a release looks at.
				a.out().Step(ui.OK, fmt.Sprintf("wrote %s: v1 pass %d, fail %d, skipped %d, not-tested %d", outPath,
					summary[acceptance.StatusPass], summary[acceptance.StatusFail], summary[acceptance.StatusSkipped], summary[acceptance.StatusNotTested]))
			} else {
				fmt.Fprint(a.stdout, buf.String())
			}
			if gate && len(blockers) > 0 {
				return ops.Newf(ops.CategoryPrecondition, "%d v1 acceptance id(s) are not passing", len(blockers)).
					WithRemediation("run the missing tests and record their result, or state the limitation in the release notes")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&resultsPath, "results", "", "results document (docs/observations/acceptance-results.yaml)")
	cmd.Flags().StringVar(&outPath, "out", "", "write the Markdown report to this file instead of stdout")
	cmd.Flags().BoolVar(&gate, "gate", false, "exit non-zero when any v1 id is not passing")
	return cmd
}
