package server

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/spf13/cobra"

	"github.com/xprees/pocketbase-mcp/internal/apikeys"
	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/migrations"
)

// Command returns "mcp keys", for people with access to the server. They count
// as superusers. Messages go to os.Stderr directly, because PocketBase replaces
// the error output of its commands.
func Command(app core.App, load func() (*config.Config, error)) *cobra.Command {
	var profile, account, name string
	var days int
	var scopes []string

	// Not in PersistentPreRun, which would replace PocketBase's own.
	open := func() (*apikeys.Keys, error) {
		cfg, err := load()
		if err != nil {
			return nil, err
		}
		if _, err := app.FindCachedCollectionByNameOrId(migrations.APIKeys); err != nil {
			return nil, errors.New("start the server once before you manage keys")
		}
		return apikeys.New(app, cfg), nil
	}

	create := &cobra.Command{
		Use: "create", Short: "Create an API key and print it once", Args: cobra.NoArgs, SilenceUsage: true,
		Example: "mcp keys create --profile users --account ada@example.com --name laptop --days 30",
		RunE: func(cmd *cobra.Command, _ []string) error {
			keys, err := open()
			if err != nil {
				return err
			}
			owner, err := keys.Account(profile, account)
			if err != nil {
				return err
			}
			secret, key, err := keys.Create(apikeys.Request{
				Account: owner, Creator: config.CreatorSuperuser, CreatedBy: "command line",
				Name: name, Days: days, Scopes: scopes,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "Key %s works until %s. It is not shown again:\n", key.ID, key.ExpiresAt.Format(time.DateOnly))
			fmt.Fprintln(cmd.OutOrStdout(), secret)
			return nil
		},
	}
	create.Flags().StringVar(&name, "name", "", "what the key is for")
	create.Flags().IntVar(&days, "days", 0, "days until it expires (default: the longest allowed)")
	create.Flags().StringSliceVar(&scopes, "scopes", nil, "scopes, separated by commas (default: all of the profile)")
	_ = create.MarkFlagRequired("name")

	list := &cobra.Command{
		Use: "list", Short: "List the API keys of an account", Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			keys, err := open()
			if err != nil {
				return err
			}
			owner, err := keys.Account(profile, account)
			if err != nil {
				return err
			}
			all, err := keys.List(owner)
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tNAME\tKEY\tEXPIRES\tSCOPES")
			for _, k := range all {
				fmt.Fprintf(w, "%s\t%q\t%s...\t%s\t%s\n", k.ID, k.Name, k.Prefix, k.ExpiresAt.Format(time.DateOnly), strings.Join(k.Scopes, " "))
			}
			return w.Flush()
		},
	}
	for _, c := range []*cobra.Command{create, list} {
		c.Flags().StringVar(&profile, "profile", "", "profile in mcp.yaml")
		c.Flags().StringVar(&account, "account", "", "ID or email address of the owner")
		_ = c.MarkFlagRequired("profile")
		_ = c.MarkFlagRequired("account")
	}

	revoke := &cobra.Command{
		Use: "revoke ID", Short: "Stop an API key", Args: cobra.ExactArgs(1), SilenceUsage: true,
		RunE: func(_ *cobra.Command, args []string) error {
			keys, err := open()
			if err != nil {
				return err
			}
			if err := keys.Revoke(args[0]); err != nil {
				return err
			}
			fmt.Fprintln(os.Stderr, "Revoked.")
			return nil
		},
	}

	group := &cobra.Command{Use: "keys", Short: "Manage API keys"}
	group.AddCommand(create, list, revoke)
	root := &cobra.Command{Use: "mcp", Short: "Manage the MCP server"}
	root.AddCommand(group)
	return root
}
