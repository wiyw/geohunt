package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/wiyw/geohunt/internal/store"
)

var historyCmd = &cobra.Command{
	Use:     "history",
	Aliases: []string{"hist"},
	Short:   "List past scans stored in the local SQLite database",
	RunE: func(cmd *cobra.Command, args []string) error {
		st, err := store.Open("")
		if err != nil {
			return fmt.Errorf("opening history database: %w", err)
		}
		defer st.Close()

		records, err := st.RecentScans(30)
		if err != nil {
			return err
		}
		if len(records) == 0 {
			fmt.Println(subtleStyle.Render("No scans yet. Run `geohunt scan <file>` first."))
			return nil
		}
		rows := make([][]string, 0, len(records))
		for _, rec := range records {
			top := rec.TopCandidate
			if top == "" {
				top = "-"
			}
			rows = append(rows, []string{
				rec.StartedAt.Format("2006-01-02 15:04"),
				truncateName(rec.Input, 34),
				fmt.Sprintf("%d", rec.Tier),
				rec.Model,
				fmt.Sprintf("%d", rec.CandidateCount),
				truncateName(top, 40),
			})
		}
		fmt.Println(titleStyle.Render("Scan history") + subtleStyle.Render("  ("+st.Path+")"))
		fmt.Print(renderTable([]string{"WHEN", "INPUT", "TIER", "MODEL", "CANDS", "TOP CANDIDATE"}, rows))
		return nil
	},
}
