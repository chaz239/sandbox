package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

func forkCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "fork <id>",
		Short: "Live-fork a running sandbox into an independent child (the parent keeps running)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			_, c, err := dialClient()
			if err != nil {
				return err
			}
			sb, err := c.Fork(cmd.Context(), args[0], name)
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "sandbox %s forked from %s\n", sb.ID, args[0])
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(sb)
		},
	}
	addClientFlags(cmd)
	cmd.Flags().StringVar(&name, "name", "", "display name for the child sandbox")
	return cmd
}
