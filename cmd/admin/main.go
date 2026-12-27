// Command admin manages the database, the moderators and the Instagram token.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"boardarchives-backend/internal/config"
	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/gateway/instagram"
	"boardarchives-backend/internal/gateway/storage"
	"boardarchives-backend/internal/repository/postgres"
	"boardarchives-backend/internal/secure"
	"boardarchives-backend/internal/usecase"

	"golang.org/x/term"
)

const usage = `Usage: admin <command>

  migrate                                       create or update the database schema
  create-bucket                                 create the bucket (local development)
  moderator list
  moderator create -email E -name N             asks for the password
  moderator reset-password -email E             asks for the password, ends sessions
  moderator disable -email E                    ends sessions
  moderator enable -email E
  instagram set-token [-expires-in-days N]      asks for the token; 0 = never expires
  instagram check                               test the token and show the daily quota

Passwords and tokens are read from standard input when it is not a terminal.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		var v *domain.ValidationError
		if errors.As(err, &v) {
			for _, f := range v.Fields {
				fmt.Fprintf(os.Stderr, "  %s %s\n", f.Field, f.Message)
			}
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	n := 1
	if len(args) > 1 && (args[0] == "moderator" || args[0] == "instagram") {
		n = 2
	}
	if len(args) < n {
		fmt.Print(usage)
		return nil
	}
	command := strings.Join(args[:n], " ")
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	email := flags.String("email", "", "moderator's email")
	name := flags.String("name", "", "display name")
	days := flags.Int("expires-in-days", 60, "validity of the token; 0 = never expires")
	if err := flags.Parse(args[n:]); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if command == "create-bucket" {
		return storage.New(cfg.Storage).CreateBucket(ctx)
	}
	db, err := postgres.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	auth := &usecase.Auth{Moderators: postgres.Moderators{DB: db}, Passwords: secure.Argon2id{}}
	keys, err := secure.NewKeys(cfg.Secret)
	if err != nil {
		return err
	}
	tokens := postgres.InstagramTokens{DB: db, Cipher: keys}

	switch command {
	case "migrate":
		results, err := db.Migrate(ctx)
		for _, r := range results {
			fmt.Println(r)
		}
		if err == nil {
			fmt.Println("schema is up to date")
		}
		return err

	case "moderator list":
		mods, err := auth.Moderators.List(ctx)
		for _, m := range mods {
			state := "active"
			if m.DisabledAt != nil {
				state = "disabled"
			}
			fmt.Printf("%-9s %s (%s)\n", state, m.Email, m.DisplayName)
		}
		return err

	case "moderator create":
		password, err := newPassword()
		if err != nil {
			return err
		}
		m, err := auth.CreateModerator(ctx, *email, *name, password)
		if err == nil {
			fmt.Println("created", m.Email)
		}
		return err

	case "moderator reset-password":
		password, err := newPassword()
		if err != nil {
			return err
		}
		return auth.ResetPassword(ctx, *email, password)

	case "moderator disable", "moderator enable":
		return auth.SetDisabled(ctx, *email, command == "moderator disable")

	case "instagram set-token":
		value, err := secret("Access token: ")
		if err != nil {
			return err
		}
		value = strings.TrimSpace(value)
		if value == "" || *days < 0 {
			return errors.New("a token and a validity of 0 days or more are required")
		}
		t := usecase.InstagramToken{Value: value}
		if *days > 0 {
			at := time.Now().AddDate(0, 0, *days)
			t.ExpiresAt = &at
		}
		return tokens.Save(ctx, t)

	case "instagram check":
		if cfg.Instagram.UserID == "" {
			return errors.New("INSTAGRAM_USER_ID is not set")
		}
		used, total, err := instagram.New(cfg.Instagram, tokens).Quota(ctx)
		if err == nil {
			fmt.Printf("token works, %d of %d posts used in the last 24 hours\n", used, total)
		}
		return err
	}
	return fmt.Errorf("unknown command %q\n\n%s", command, usage)
}

func newPassword() (string, error) {
	p, err := secret("Password (12 characters or more): ")
	if err != nil || !term.IsTerminal(int(os.Stdin.Fd())) {
		return p, err
	}
	again, err := secret("Repeat the password: ")
	if err == nil && again != p {
		err = errors.New("the passwords differ")
	}
	return p, err
}

// secret reads a line without echoing it. It is never taken from the command
// line, which other users of the machine and the shell history can see.
func secret(prompt string) (string, error) {
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return strings.TrimRight(line, "\r\n"), err
}
