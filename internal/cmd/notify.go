package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"

	"github.com/Rivil/dross/internal/notify"
)

// The channel names `dross notify set` and `dross notify off` take.
const (
	channelDesktop = "desktop"
	channelPush    = "push"
)

// defaultNtfyServer is where a push goes when no server was ever named.
const defaultNtfyServer = "https://ntfy.sh"

// maxTokenInput bounds what is read from stdin for a token. More than this is
// refused, never cut short.
const maxTokenInput = 4096

// notifyGOOS is the system `set desktop` checks for. A var so a test can be on
// another one.
var notifyGOOS = runtime.GOOS

// isTerminal reports whether in is a terminal. A var so a test needs no pty.
var isTerminal = func(in io.Reader) bool {
	f, ok := in.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// Notify manages where this machine sends word that a detached run has ended.
func Notify() *cobra.Command {
	c := &cobra.Command{
		Use:   "notify",
		Short: "Choose where this machine sends word that a detached run has ended",
		Long: `The channels are this machine's, kept in ~/.claude/dross/notify.toml, and
apply to every repo on it. A repo whose .dross/ names a channel is refused.`,
	}
	c.AddCommand(notifySet(), notifyShow(), notifyTest(), notifyOff(), notifyWatch())
	return c
}

func notifySet() *cobra.Command {
	c := &cobra.Command{
		Use:   "set",
		Short: "Turn a notification channel on",
	}
	c.AddCommand(notifySetDesktop(), notifySetPush())
	return c
}

func notifySetDesktop() *cobra.Command {
	return &cobra.Command{
		Use:   channelDesktop,
		Short: "Turn on desktop notifications (macOS only)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			path, err := notifyPath()
			if err != nil {
				return err
			}
			if notifyGOOS != "darwin" {
				return fmt.Errorf("desktop notifications are sent by a macOS launchd job, and this machine runs %s; use `dross notify set push` instead", notifyGOOS)
			}
			cfg, err := notify.Load(path)
			if err != nil {
				return err
			}
			cfg.Desktop = true
			if err := notify.Save(path, cfg); err != nil {
				return err
			}
			printChannels(path, cfg)
			return nil
		},
	}
}

func notifySetPush() *cobra.Command {
	var topic, server string
	var tokenStdin bool
	c := &cobra.Command{
		Use:   channelPush,
		Short: "Turn on push notifications through an ntfy topic",
		Long: `Sends each push to a topic on https://ntfy.sh or on your own ntfy server.

An access token is only ever read from stdin, as one line:

  pbpaste | dross notify set push --topic <topic> --token-stdin

Without --token-stdin a token that is already set stays for the same server,
and is dropped for another one.`,
		// Not cobra.NoArgs, which quotes the argument: a token pasted after
		// --token-stdin lands here.
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return errors.New("`dross notify set push` takes flags only; a token goes in on stdin, with --token-stdin")
			}
			return nil
		},
		RunE: func(c *cobra.Command, _ []string) error {
			path, err := notifyPath()
			if err != nil {
				return err
			}
			cfg, err := notify.Load(path)
			if err != nil {
				return err
			}
			old := cfg.Ntfy
			cfg.Ntfy = notify.Ntfy{Server: server, Topic: topic}
			if !c.Flags().Changed("server") {
				cfg.Ntfy.Server = defaultNtfyServer
				if old.Server != "" {
					cfg.Ntfy.Server = old.Server
				}
			}
			dropped := false
			switch {
			case tokenStdin:
				if cfg.Ntfy.Token, err = readToken(c.InOrStdin()); err != nil {
					return err
				}
			case sameServer(old.Server, cfg.Ntfy.Server):
				cfg.Ntfy.Token = old.Token
			default:
				dropped = old.Token != ""
			}
			if err := notify.Save(path, cfg); err != nil {
				return err
			}
			printChannels(path, cfg)
			if dropped {
				Print("The token was for the previous server and has been dropped. If this one needs a token, run the command again with --token-stdin.")
			}
			return nil
		},
	}
	c.Flags().StringVar(&topic, "topic", "", "ntfy topic to send to: 1 to 64 letters, digits, - or _ (required)")
	c.Flags().StringVar(&server, "server", "", "ntfy server URL (default: the one already set, else "+defaultNtfyServer+")")
	c.Flags().BoolVar(&tokenStdin, "token-stdin", false, "read an access token from stdin, as one line")
	_ = c.MarkFlagRequired("topic") // fails only for a flag that does not exist
	// pflag quotes a value it can't use, and --token-stdin=<token> is one.
	c.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		var bad *pflag.InvalidValueError
		if errors.As(err, &bad) && bad.GetFlag().Name == "token-stdin" {
			return errors.New("--token-stdin takes no value; the token goes in on stdin")
		}
		return decorateFlagError(c, err)
	})
	return c
}

func notifyShow() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "show",
		Short: "Print the notification channels; of a token, only whether one is set",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			path, err := notifyPath()
			if err != nil {
				return err
			}
			cfg, err := notify.Load(path)
			if err != nil {
				return err
			}
			if asJSON {
				return emitJSON(cfg) // notify.Token marshals redacted
			}
			printChannels(path, cfg)
			if !cfg.Configured() {
				Print("Turn one on with `dross notify set desktop` or `dross notify set push --topic <topic>`.")
			}
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "emit the channels as a bare JSON document, a token redacted")
	return c
}

func notifyOff() *cobra.Command {
	return &cobra.Command{
		Use:       "off [desktop|push]",
		Short:     "Turn one notification channel off, or all of them",
		Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		ValidArgs: []string{channelDesktop, channelPush},
		RunE: func(_ *cobra.Command, args []string) error {
			path, err := notifyPath()
			if err != nil {
				return err
			}
			cfg, err := notify.Load(path)
			// Turning everything off needs nothing from the file, so one that
			// can't be loaded is replaced: it may still hold a token.
			if err != nil && len(args) > 0 {
				return err
			}
			loadErr := err

			want := notify.Config{}
			if len(args) > 0 {
				want = cfg
				switch args[0] {
				case channelDesktop:
					want.Desktop = false
				case channelPush:
					want.Ntfy = notify.Ntfy{}
				}
			}
			if loadErr != nil || want != cfg {
				if err := notify.Save(path, want); err != nil {
					return err
				}
			} else {
				Print("Already off; nothing changed.")
			}
			if loadErr != nil {
				Printf("Replaced a file that could not be loaded: %v\n", loadErr) // never holds a value from the file
			}
			printChannels(path, want)
			if len(args) == 0 || args[0] == channelPush {
				Print("Runs already dispatched with push on still push from their host.")
			}
			return nil
		},
	}
}

// notifyPath is this machine's channel config, once the repo has been checked:
// every `dross notify` verb a person runs goes through here first.
//
// The check covers the working directory and everything above it, rather than
// the one root dross resolves: it must also hold in a half-built .dross/, and
// outside a repo there is nothing for it to find.
func notifyPath() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if err := notify.RefuseRepoChannels(dir); err != nil {
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return notify.Path(home), nil
}

// readToken reads an ntfy token from in: one line, with or without its line
// break. Its errors never quote what was read.
func readToken(in io.Reader) (notify.Token, error) {
	if isTerminal(in) {
		return "", errors.New("--token-stdin: stdin is a terminal, which would show the token as you type it; pipe it in instead, e.g. from the clipboard: pbpaste | dross notify set push --topic <topic> --token-stdin")
	}
	b, err := io.ReadAll(io.LimitReader(in, maxTokenInput+1))
	if err != nil {
		return "", fmt.Errorf("read the token from stdin: %w", err)
	}
	line := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	switch {
	case len(b) > maxTokenInput:
		return "", fmt.Errorf("--token-stdin: stdin holds more than %d bytes, which is no token", maxTokenInput)
	case line == "":
		return "", errors.New("--token-stdin: stdin is empty; nothing was changed")
	case strings.ContainsAny(line, "\r\n"):
		return "", errors.New("--token-stdin: stdin holds more than one line; nothing was changed")
	}
	return notify.Token(line), nil
}

// sameServer compares two server URLs as the push does: a trailing slash makes
// no difference.
func sameServer(a, b string) bool {
	return strings.TrimRight(a, "/") == strings.TrimRight(b, "/")
}

// printChannels prints cfg for a person. Of the token it says only whether
// there is one.
func printChannels(path string, cfg notify.Config) {
	desktop, push := "off", "off"
	if cfg.Desktop {
		desktop = "on"
	}
	if cfg.PushConfigured() {
		token := "no token"
		if cfg.Ntfy.Token != "" {
			token = "token set"
		}
		push = fmt.Sprintf("on (server %s, topic %s, %s)", cfg.Ntfy.Server, cfg.Ntfy.Topic, token)
	}
	Printf("# %s\ndesktop: %s\npush:    %s\n", path, desktop, push)
}
