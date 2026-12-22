// Command licensor is the vendor's side of licensing. It never goes to a site, and neither does the key that it signs
// with.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/lecorrr/cctv-platform/internal/licence"
)

const usage = `usage: licensor COMMAND
  new-key -name NAME                make a key for signing: licence.key, which is secret, and licence.pub for the builds
  issue -customer NAME -cameras N -until 2027-12-31 [-features A,B] < request.json > licence.txt
                                    sign a licence for the installation that sent the request
  show < licence.txt                check a licence and print what it grants`

const (
	secretFile = "licence.key"
	publicFile = "licence.pub"
)

func main() {
	commands := map[string]func([]string) error{"new-key": newKey, "issue": issue, "show": show}
	if len(os.Args) < 2 || commands[os.Args[1]] == nil {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := commands[os.Args[1]](os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "licensor:", err)
		os.Exit(1)
	}
}

func newKey(args []string) error {
	flags := flag.NewFlagSet("new-key", flag.ExitOnError)
	name := flags.String("name", "vendor-"+time.Now().Format("2006"), "")
	_ = flags.Parse(args)
	key, err := licence.NewSigningKey(*name)
	if err != nil {
		return err
	}
	secret, err := key.PEM()
	if err != nil {
		return err
	}
	// A key that is there has signed licences, and nothing can replace it.
	file, err := os.OpenFile(secretFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err = file.Write(secret); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.WriteFile(publicFile, []byte(key.Public()+"\n"), 0o644); err != nil { //nolint:gosec // it is public
		return err
	}
	fmt.Fprintf(os.Stderr, "made the key %s\n", key.ID)
	return nil
}

func issue(args []string) error {
	flags := flag.NewFlagSet("issue", flag.ExitOnError)
	customer := flags.String("customer", "", "")
	cameras := flags.Int("cameras", 0, "")
	until := flags.String("until", "", "the last day, in UTC")
	features := flags.String("features", "", fmt.Sprint("separated by commas, of ", licence.Features()))
	_ = flags.Parse(args)
	last, err := time.Parse(time.DateOnly, *until)
	if err != nil {
		return fmt.Errorf("-until %q: use a day like 2027-12-31", *until)
	}
	var request licence.Request
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&request); err != nil {
		return fmt.Errorf("read the request: %w", err)
	}
	data, err := os.ReadFile(secretFile)
	if err != nil {
		return err
	}
	key, err := licence.ParseSigningKey(data)
	if err != nil {
		return err
	}
	var chosen []licence.Feature
	for name := range strings.SplitSeq(*features, ",") {
		if name = strings.TrimSpace(name); name != "" {
			chosen = append(chosen, licence.Feature(name))
		}
	}
	terms, err := licence.NewTerms(request.Installation, *customer, time.Now(), last.AddDate(0, 0, 1), *cameras, chosen)
	if err != nil {
		return err
	}
	if err := terms.Fits(request.Usage); err != nil {
		return fmt.Errorf("the installation would refuse this licence: %w", err)
	}
	text, err := terms.Sign(key)
	if err != nil {
		return err
	}
	fmt.Print(text)
	return nil
}

func show(args []string) error {
	_ = flag.NewFlagSet("show", flag.ExitOnError).Parse(args)
	public, err := os.ReadFile(publicFile)
	if err != nil {
		return err
	}
	keys, err := licence.ParseKeys(string(public))
	if err != nil {
		return err
	}
	text, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return err
	}
	t, err := licence.Parse(string(text), keys)
	if err != nil {
		return err
	}
	fmt.Println(t)
	return nil
}
