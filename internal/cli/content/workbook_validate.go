package content

import (
	"context"
	"errors"

	"github.com/ahillspace/tadx/actions/workbook"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/spf13/cobra"
)

type WorkbookValidator interface {
	ValidateWorkbook(context.Context, string, string) (workbook.ValidationReport, error)
}

func newWorkbookValidate(service WorkbookValidator, renderer Renderer) *cobra.Command {
	var file, original string
	var limit int
	cmd := &cobra.Command{Use: "validate", Short: "Check XML or compare two workbooks.", Annotations: map[string]string{"tadx.capability": "workbook.validate"}, Args: noContentArgs("workbook.validate"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 || limit > 1000 {
				return clierr.Usage("workbook.validate", errors.New("--limit must be between 1 and 1000"))
			}
			result, err := service.ValidateWorkbook(cmd.Context(), file, original)
			if err != nil {
				if result.Status != "" {
					return clierr.WithOutput(result.Limit(limit), err)
				}
				return err
			}
			return renderer.Render(result.Limit(limit))
		}}
	cmd.Flags().IntVar(&limit, "limit", 12, "maximum warnings to display (1 to 1000)")
	cmd.Flags().StringVar(&file, "file", "", "edited .twb file")
	cmd.Flags().StringVar(&original, "original", "", "original .twb used to identify newly introduced warnings")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}
