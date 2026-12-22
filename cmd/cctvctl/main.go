// Command cctvctl prepares and administers an installation. It works with the owner's rights, so it is for the
// administrator of the server and not for operators.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"os/user"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lecorrr/cctv-platform/internal/access"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/operator"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
)

type command struct {
	name, arguments, help string
	run                   func(ctx context.Context, args []string) error
}

var commands = []command{
	{"setup", "", "create or update the databases, the streams and the vector collection", setup},
	{"user add", "-login NAME -role ROLE -groups A,B", "add a user; the password is read from the standard input", addUser},
	{"user disable", "-login NAME", "disable a user and end their sessions", disableUser},
	{"device add", "-name NAME -camera CAMERA=GROUP ...", "register a device with its cameras and print its key", addDevice},
	{"audit verify", "", "check that no audit record was changed or removed", verifyAudit},
	{"dead-letters list", "", "show the messages that could not be processed", listDeadLetters},
	{"dead-letters replay", "", "process them again, after the cause is fixed", replayDeadLetters},
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	line := strings.Join(os.Args[1:], " ")
	for _, c := range commands {
		if line == c.name || strings.HasPrefix(line, c.name+" ") {
			if err := c.run(ctx, os.Args[1+len(strings.Fields(c.name)):]); err != nil {
				fmt.Fprintln(os.Stderr, "cctvctl:", err)
				os.Exit(1)
			}
			return
		}
	}
	fmt.Fprintln(os.Stderr, "usage: cctvctl COMMAND")
	for _, c := range commands {
		fmt.Fprintf(os.Stderr, "  %-66s %s\n", strings.TrimSpace(c.name+" "+c.arguments), c.help)
	}
	os.Exit(2)
}

type database struct {
	URL string `env:"DATABASE_URL,required,unset"`
}

func openStore(ctx context.Context) (*postgres.Store, error) {
	cfg, err := env.ParseAs[database]()
	if err != nil {
		return nil, err
	}
	return postgres.Open(ctx, cfg.URL, "cctvctl")
}

func openStream() (*nats.Conn, jetstream.JetStream, error) {
	cfg, err := env.ParseAs[bus.Config]()
	if err != nil {
		return nil, nil, err
	}
	nc, err := nats.Connect(cfg.URL, nats.Name("cctvctl"), nats.UserInfo(cfg.User, cfg.Password), nats.CustomInboxPrefix("_INBOX_"+cfg.User))
	if err != nil {
		return nil, nil, fmt.Errorf("NATS: %w", err)
	}
	js, err := jetstream.New(nc)
	return nc, js, err
}

func setup(ctx context.Context, _ []string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cfg, err := env.ParseAs[struct {
		Database   database
		Sizes      bus.Sizes
		ClickHouse clickhouse.Config
		Qdrant     qdrant.Config
	}]()
	if err != nil {
		return err
	}
	if err := postgres.Migrate(ctx, cfg.Database.URL); err != nil {
		return err
	}
	fmt.Println("PostgreSQL is up to date")
	if err := clickhouse.Migrate(ctx, cfg.ClickHouse); err != nil {
		return err
	}
	fmt.Println("ClickHouse is up to date")
	index, err := qdrant.Open(cfg.Qdrant)
	if err != nil {
		return err
	}
	defer index.Close()
	if err := index.Setup(ctx); err != nil {
		return err
	}
	fmt.Println("Qdrant is up to date")
	nc, js, err := openStream()
	if err != nil {
		return err
	}
	defer nc.Close()
	if err := bus.Setup(ctx, js, cfg.Sizes); err != nil {
		return err
	}
	fmt.Println("NATS is up to date")
	return nil
}

// actor names the person at the keyboard in the audit log.
func actor() string {
	if name := os.Getenv("SUDO_USER"); name != "" {
		return "cctvctl:" + name
	}
	if u, err := user.Current(); err == nil {
		return "cctvctl:" + u.Username
	}
	return "cctvctl"
}

func addUser(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("user add", flag.ExitOnError)
	login := flags.String("login", "", "")
	role := flags.String("role", "", "operator, analyst, supervisor or auditor")
	groups := flags.String("groups", "", "camera groups, separated by commas")
	_ = flags.Parse(args)
	if *login == "" || !access.Role(*role).Valid() {
		return errors.New("user add needs -login and a -role of operator, analyst, supervisor or auditor")
	}
	password, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if password = strings.TrimRight(password, "\r\n"); password == "" {
		return fmt.Errorf("no password on the standard input: %w", err)
	}
	hash, err := operator.HashPassword(*login, password)
	if err != nil {
		return err
	}
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	names := slices.DeleteFunc(strings.Split(*groups, ","), func(s string) bool { return s == "" })
	err = store.AddUser(ctx, actor(), postgres.NewUser{Login: strings.ToLower(*login), PasswordHash: hash, Role: access.Role(*role), CameraGroups: names})
	if err != nil {
		return err
	}
	fmt.Printf("added %s as %s\n", strings.ToLower(*login), *role)
	return nil
}

func disableUser(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("user disable", flag.ExitOnError)
	login := flags.String("login", "", "")
	_ = flags.Parse(args)
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.DisableUser(ctx, actor(), strings.ToLower(*login)); err != nil {
		return err
	}
	fmt.Println("disabled", *login)
	return nil
}

func addDevice(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("device add", flag.ExitOnError)
	name := flags.String("name", "", "")
	var cameras []postgres.NewCamera
	flags.Func("camera", "CAMERA=GROUP, once per camera", func(value string) error {
		camera, group, ok := strings.Cut(value, "=")
		if !ok || camera == "" || group == "" {
			return errors.New("expected CAMERA=GROUP")
		}
		cameras = append(cameras, postgres.NewCamera{Name: camera, Group: group})
		return nil
	})
	_ = flags.Parse(args)
	if *name == "" || len(cameras) == 0 {
		return errors.New("device add needs -name and at least one -camera")
	}
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	key := rand.Text() + rand.Text()
	ids, err := store.AddDevice(ctx, actor(), *name, key, cameras)
	if err != nil {
		return err
	}
	byName := make(map[string]string, len(ids))
	for i, id := range ids {
		byName[cameras[i].Name] = id.String()
	}
	// The key is shown this once; the database has only its hash.
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	return out.Encode(map[string]any{"device": *name, "key": key, "cameras": byName})
}

func verifyAudit(ctx context.Context, _ []string) error {
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	nc, js, err := openStream()
	if err != nil {
		return err
	}
	defer nc.Close()
	head, err := bus.LastAuditHead(ctx, js)
	if err != nil {
		return err
	}
	count, err := audit.Verify(func(check func(audit.Record) error) error { return store.EachAuditRecord(ctx, check) }, head)
	if err != nil {
		return err
	}
	fmt.Printf("%d records, the chain is intact\n", count)
	return nil
}

func listDeadLetters(ctx context.Context, _ []string) error {
	nc, js, err := openStream()
	if err != nil {
		return err
	}
	defer nc.Close()
	count := 0
	err = bus.EachDeadLetter(ctx, js, func(l bus.DeadLetter) error {
		count++
		fmt.Printf("%d  %s  %-14s %s\n    %s\n", l.Sequence, l.At.Local().Format(time.DateTime), l.Consumer, l.Subject, l.Reason)
		return nil
	})
	fmt.Println(count, "dead letters")
	return err
}

func replayDeadLetters(ctx context.Context, _ []string) error {
	nc, js, err := openStream()
	if err != nil {
		return err
	}
	defer nc.Close()
	count := 0
	err = bus.EachDeadLetter(ctx, js, func(l bus.DeadLetter) error {
		count++
		return bus.Replay(ctx, js, l)
	})
	fmt.Println(count, "dead letters put back")
	return err
}
