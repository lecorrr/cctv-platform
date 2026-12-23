// Package link is how a site and its centre ask each other, over the one connection that the site opens. Nothing is
// stored on the way: whoever asked and got no answer asks again.
package link

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"google.golang.org/protobuf/proto"
)

// What a site asks its centre, and with Search what the centre asks a site.
const (
	Status      = "status"
	Alerts      = "alerts"
	Watchlist   = "watchlist"
	Certificate = "certificate"
	Search      = "search"
)

const (
	// WatchlistChanged makes the sites ask for the watchlist at once. It may get lost, so they also ask on their own.
	WatchlistChanged = "centre.v1.watchlist-changed"

	sitePrefix = "sites.v1."
)

// SubjectOf is what a site may ask on, or be asked on.
func SubjectOf(site uuid.UUID, what string) string { return sitePrefix + site.String() + "." + what }

// InboxPrefix keeps the answers for one site apart from those for the others.
func InboxPrefix(site uuid.UUID) string { return "_INBOX_" + site.String() }

func siteOf(subject string) (uuid.UUID, error) {
	id, _, _ := strings.Cut(strings.TrimPrefix(subject, sitePrefix), ".")
	return uuid.Parse(id)
}

var (
	// ErrAway means that there was no answer. Asking again later may help.
	ErrAway = errors.New("no answer from the other side")
	// ErrRefused means that the same question will never get another answer.
	ErrRefused = errors.New("refused by the other side")
)

// Refuse marks an error as final, so that the other side does not ask the same again.
func Refuse(err error) error { return fmt.Errorf("%w: %w", ErrRefused, err) }

// Reason is why the other side refused, for people.
func Reason(err error) string { return strings.TrimPrefix(err.Error(), ErrRefused.Error()+": ") }

// The names are those of the NATS services framework, so that its tools show them.
const (
	headerError = "Nats-Service-Error"
	headerCode  = "Nats-Service-Error-Code"
	codeRefused = 400
	codeAway    = 503
)

// Ask sends a question and fills the answer. The context needs a deadline.
func Ask(ctx context.Context, nc *nats.Conn, subject string, question, answer proto.Message) error {
	data, err := proto.Marshal(question)
	if err != nil {
		return fmt.Errorf("encode the question: %w", err)
	}
	msg, err := nc.RequestWithContext(ctx, subject, data)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAway, err)
	}
	if text := msg.Header.Get(headerError); text != "" {
		if msg.Header.Get(headerCode) == strconv.Itoa(codeRefused) {
			return fmt.Errorf("%w: %s", ErrRefused, text)
		}
		return fmt.Errorf("%w: %s", ErrAway, text)
	}
	if err := proto.Unmarshal(msg.Data, answer); err != nil {
		return fmt.Errorf("decode the answer: %w", err)
	}
	return nil
}

func failure(err error) *nats.Msg {
	code, text := codeAway, "try again later" // why is in the log on this side
	if errors.Is(err, ErrRefused) {
		code, text = codeRefused, Reason(err)
	}
	return &nats.Msg{Header: nats.Header{headerError: {text}, headerCode: {strconv.Itoa(code)}}}
}

const (
	answerTimeout = 10 * time.Second
	// How many questions of one kind are worked on at a time. The others wait.
	parallel = 8
)

// AnswerSites answers what any site asks.
func AnswerSites[Q any, P question[Q]](ctx context.Context, nc *nats.Conn, what string, log *slog.Logger, handle Handler[Q]) error {
	return answer[Q, P](ctx, nc, sitePrefix+"*."+what, log, handle)
}

// AnswerCentre answers what the centre asks one site.
func AnswerCentre[Q any, P question[Q]](ctx context.Context, nc *nats.Conn, site uuid.UUID, what string, log *slog.Logger, handle Handler[Q]) error {
	return answer[Q, P](ctx, nc, SubjectOf(site, what), log, handle)
}

// Handler answers one question. The site is the one that asks, or the one that is asked.
type Handler[Q any] func(ctx context.Context, site uuid.UUID, question *Q) (proto.Message, error)

// question is satisfied by *Q for every generated message Q.
type question[Q any] interface {
	*Q
	proto.Message
}

func answer[Q any, P question[Q]](ctx context.Context, nc *nats.Conn, subject string, log *slog.Logger, handle Handler[Q]) error {
	return serve(ctx, nc, subject, log, func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		site, err := siteOf(msg.Subject)
		if err != nil {
			return nil, Refuse(fmt.Errorf("the subject names no site: %w", err))
		}
		asked := new(Q)
		if err := proto.Unmarshal(msg.Data, P(asked)); err != nil {
			return nil, Refuse(fmt.Errorf("decode the question: %w", err))
		}
		reply, err := handle(ctx, site, asked)
		if err != nil {
			return nil, err
		}
		data, err := proto.Marshal(reply)
		return &nats.Msg{Data: data}, err
	})
}

func serve(ctx context.Context, nc *nats.Conn, subject string, log *slog.Logger, handle func(context.Context, *nats.Msg) (*nats.Msg, error)) error {
	places := make(chan struct{}, parallel)
	sub, err := nc.Subscribe(subject, func(msg *nats.Msg) {
		places <- struct{}{}
		go func() {
			defer func() { <-places }()
			ctx, cancel := context.WithTimeout(ctx, answerTimeout)
			defer cancel()
			reply, err := handle(ctx, msg)
			if err != nil {
				log.Warn("a question has no answer", "subject", msg.Subject, "error", err)
				reply = failure(err)
			}
			if err := msg.RespondMsg(reply); err != nil {
				log.Warn("cannot send an answer", "subject", msg.Subject, "error", err)
			}
		}()
	})
	if err != nil {
		return fmt.Errorf("listen on %s: %w", subject, err)
	}
	context.AfterFunc(ctx, func() { _ = sub.Unsubscribe() })
	return nil
}

const (
	// The parts of the centre itself ask its sites through this subject on their own NATS.
	forwardPrefix = "centre.v1.search."
	// SearchTimeout is how long a site has for a search.
	SearchTimeout  = 8 * time.Second
	forwardTimeout = SearchTimeout + time.Second
)

// Forward passes the searches on that come from inside the centre, and the answers of the sites back.
func Forward(ctx context.Context, inside, sites *nats.Conn, log *slog.Logger) error {
	return serve(ctx, inside, forwardPrefix+"*", log, func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		site, err := uuid.Parse(strings.TrimPrefix(msg.Subject, forwardPrefix))
		if err != nil {
			return nil, Refuse(fmt.Errorf("the subject names no site: %w", err))
		}
		ctx, cancel := context.WithTimeout(ctx, SearchTimeout)
		defer cancel()
		reply, err := sites.RequestWithContext(ctx, SubjectOf(site, Search), msg.Data)
		if err != nil {
			return nil, err
		}
		return &nats.Msg{Data: reply.Data, Header: reply.Header}, nil
	})
}

// AskSite searches a site from inside the centre.
func AskSite(ctx context.Context, inside *nats.Conn, site uuid.UUID, question, answer proto.Message) error {
	ctx, cancel := context.WithTimeout(ctx, forwardTimeout)
	defer cancel()
	return Ask(ctx, inside, forwardPrefix+site.String(), question, answer)
}
