package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// check runs the link checks of `run` once and prints a table (SPEC
// §4.1). It exits with an error when a link is refused.
func check(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", defaultConfig, "the configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return err
	}
	bot, _, err := tokens()
	if err != nil {
		return err
	}

	c, tail := statefsClients(cfg)
	_, links := linkChecker(cfg, c, tail, slackClient(cfg, bot, nil), nil)

	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "CONVERSATION\tCHANNEL\tRESULT")
	refused := 0
	for _, l := range cfg.CoreLinks() {
		if _, err := links.Check(ctx, l); err != nil {
			refused++
			fmt.Fprintf(tw, "%s\t%s\trefused (%s): %v\n", l.Conversation, l.Channel, core.Reason(err), err)
			continue
		}
		fmt.Fprintf(tw, "%s\t%s\tok\n", l.Conversation, l.Channel)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if refused > 0 {
		return fmt.Errorf("%d of %d links are refused", refused, len(cfg.Links))
	}
	return nil
}
