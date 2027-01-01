package telegramdelivery

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"
)

type drainRoundTrip func(*http.Request) (*http.Response, error)

func (f drainRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type drainResponseBody struct {
	io.Reader
	beforeRead func()
}

func (b *drainResponseBody) Read(p []byte) (int, error) {
	if b.beforeRead != nil {
		first := b.beforeRead
		b.beforeRead = nil
		first()
	}
	return b.Reader.Read(p)
}

func (*drainResponseBody) Close() error { return nil }

type drainDeliveryStore struct {
	t                  *testing.T
	job                Job
	beforeBeginReturns func()
	claims, begins     int
	results            []Outcome
}

func (s *drainDeliveryStore) Claim(ctx context.Context) (Job, bool, error) {
	s.claims++
	if err := ctx.Err(); err != nil {
		s.t.Fatalf("Claim received an already closed admission: %v", err)
	}
	return s.job, true, nil
}

func (s *drainDeliveryStore) BeginSend(ctx context.Context, j Job, bot int64) (bool, error) {
	if ctx.Err() != nil || j != s.job || bot != 101 {
		s.t.Fatal("BeginSend did not keep its original lease/identity")
	}
	s.begins++
	if s.beforeBeginReturns != nil {
		s.beforeBeginReturns()
	}
	return true, nil
}

func (s *drainDeliveryStore) Finish(ctx context.Context, j Job, result Outcome) error {
	deadline, bounded := ctx.Deadline()
	if ctx.Err() != nil || !bounded || time.Until(deadline) > 3*time.Second || j != s.job {
		s.t.Fatal("Finish did not preserve the live bounded original lease")
	}
	s.results = append(s.results, result)
	return nil
}

func drainDelivery(t *testing.T, send drainRoundTrip) (Worker, *drainDeliveryStore) {
	t.Helper()
	i := Identity{ProjectID: "A", DestinationID: "sales", Kind: "invoice.created", Revision: 1}
	job := Job{Identity: i, Lease: "synthetic-a-original-lease", Attempt: 1, Event: Event{
		OrderRef: "HX-" + strings.Repeat("b", 32), EventRef: "EV-" + strings.Repeat("a", 32),
		Method: "usdt.bep20", AmountRaw: "1000000", OccurredAt: time.Unix(1030, 0),
	}}
	s := &drainDeliveryStore{t: t, job: job}
	token, err := NewToken("101:" + strings.Repeat("f", 30))
	if err != nil {
		t.Fatal("fixture credential rejected")
	}
	resolve := func(ctx context.Context, identity Identity) (Route, Token, error) {
		if identity != i {
			t.Fatal("different destination identity")
		}
		return Route{Identity: i, ChatID: -1000000023, ThreadID: 19, BotID: 101,
			CredentialGeneration: 1, BotMode: "global", Locale: "en"}, token, nil
	}
	return Worker{Store: s, Resolve: resolve, Transport: &Transport{client: &http.Client{Transport: send}}}, s
}

func TestDeliveryShutdownPreservesOneProvenACKAndClosesAdmission(t *testing.T) {
	t.Run("accepted_final_headers_keep_valid_ack_but_no_next_claim", func(t *testing.T) {
		step, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		stepDeadline, _ := step.Deadline()
		writes := 0
		worker, store := drainDelivery(t, func(r *http.Request) (*http.Response, error) {
			httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{})
			writes++
			var request struct {
				ChatID int64  `json:"chat_id"`
				Thread int64  `json:"message_thread_id"`
				Text   string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.ChatID != -1000000023 || request.Thread != 19 || request.Text == "" {
				t.Fatal("unexpected A request body")
			}
			reply, err := json.Marshal(map[string]any{"ok": true, "result": map[string]any{
				"message_id": 700001, "message_thread_id": request.Thread, "text": request.Text,
				"chat": map[string]any{"id": request.ChatID, "type": "supergroup"},
			}})
			if err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: &drainResponseBody{
				Reader: strings.NewReader(string(reply)),
				// Client.Do must already have returned final 200 headers.
				// Stop before reading any body bytes from its response.
				beforeRead: func() {
					stop()
					if err := r.Context().Err(); err != nil {
						t.Fatalf("shutdown canceled an accepted final response: %v", err)
					}
					if deadline, ok := r.Context().Deadline(); !ok || deadline.After(stepDeadline) {
						t.Fatal("accepted final response escaped its original deadline")
					}
				},
			}}, nil
		})
		if ok, err := worker.Once(step); !ok || err != nil {
			t.Fatalf("admitted delivery did not finish: %v %v", ok, err)
		}
		if ok, err := worker.Once(step); ok || !errors.Is(err, context.Canceled) {
			t.Fatalf("stopped worker admitted another claim: %v %v", ok, err)
		}
		if writes != 1 || store.claims != 1 || store.begins != 1 || len(store.results) != 1 ||
			store.results[0] != (Outcome{State: Delivered, Code: "telegram_ack", MessageID: 700001}) {
			t.Fatalf("expected one proven receipt, no second dispatch: writes=%d, claims=%d, begins=%d, results=%+v", writes, store.claims, store.begins, store.results)
		}
	})

	t.Run("shutdown_after_claim_does_not_start_a_wire", func(t *testing.T) {
		step, stop := context.WithCancel(context.Background())
		defer stop()
		worker, store := drainDelivery(t, func(*http.Request) (*http.Response, error) {
			t.Fatal("post-shutdown transport invoked")
			return nil, errors.New("unexpected transport")
		})
		resolve := worker.Resolve
		worker.Resolve = func(ctx context.Context, i Identity) (Route, Token, error) {
			r, token, err := resolve(ctx, i)
			stop()
			return r, token, err
		}
		if ok, err := worker.Once(step); !ok || !errors.Is(err, context.Canceled) {
			t.Fatalf("shutdown did not keep A in known prewire lease: %v %v", ok, err)
		}
		if store.claims != 1 || store.begins != 0 || len(store.results) != 0 {
			t.Fatal("shutdown advanced a claimed-but-not-dispatched job")
		}
	})

	t.Run("canceled_commit_boundary_does_not_submit_post", func(t *testing.T) {
		step, stop := context.WithCancel(context.Background())
		defer stop()
		worker, store := drainDelivery(t, func(*http.Request) (*http.Response, error) {
			t.Fatal("transport admitted after BeginSend raced shutdown")
			return nil, errors.New("unexpected transport")
		})
		store.beforeBeginReturns = stop
		if ok, err := worker.Once(step); !ok || err != nil {
			t.Fatalf("canceled durable-send boundary was not fenced: %v %v", ok, err)
		}
		if len(store.results) != 1 || store.results[0] != (Outcome{State: Unknown, Code: "ack_unknown"}) {
			t.Fatal("advanced send boundary invented a receipt or retry")
		}
	})

	t.Run("shutdown_wins_concurrent_post_admission", func(t *testing.T) {
		step, stop := context.WithCancel(context.Background())
		defer stop()
		wire, admit, observeFinal, endWire := deliveryWireContext(step)
		defer endWire()
		boundary, letAdmissionReturn := make(chan struct{}), make(chan struct{})
		out := make(chan Outcome, 1)
		attempted := make(chan struct{}, 1)
		token, err := NewToken("101:" + strings.Repeat("f", 30))
		if err != nil {
			t.Fatal("fixture credential rejected")
		}
		r := Route{Identity: Identity{ProjectID: "A", DestinationID: "sales", Kind: "invoice.created", Revision: 1},
			ChatID: -1000000023, ThreadID: 19, BotID: 101, CredentialGeneration: 1, BotMode: "global", Locale: "en"}
		transport := &Transport{client: &http.Client{Transport: drainRoundTrip(func(*http.Request) (*http.Response, error) {
			attempted <- struct{}{}
			return nil, errors.New("unexpected request dispatch")
		})}}
		go func() {
			out <- transport.sendAdmitted(wire, r, token, "synthetic A", func() bool {
				close(boundary)
				<-letAdmissionReturn
				return admit()
			}, observeFinal)
		}()
		<-boundary // The real transport path built the POST but cannot yet dispatch.
		stop()
		close(letAdmissionReturn)
		if got := <-out; got != (Outcome{State: Unknown, Code: "ack_unknown"}) {
			t.Fatalf("closed application admission returned %v", got)
		}
		select {
		case <-attempted:
			t.Fatal("new Client.Do reached RoundTrip after shutdown won admission")
		default:
		}
	})

	t.Run("connection_not_written_closes_without_post", func(t *testing.T) {
		step, stop := context.WithCancel(context.Background())
		defer stop()
		worker, store := drainDelivery(t, func(r *http.Request) (*http.Response, error) {
			stop()
			httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{})
			if err := r.Context().Err(); !errors.Is(err, context.Canceled) {
				t.Fatal("connection admission did not enforce active shutdown")
			}
			return nil, r.Context().Err()
		})
		if ok, err := worker.Once(step); !ok || err != nil || len(store.results) != 1 ||
			store.results[0] != (Outcome{State: Unknown, Code: "ack_unknown"}) {
			t.Fatal("prewrite connection cancellation produced a receipt or retry")
		}
	})

	t.Run("interim_103_and_partial_final_headers_never_arm", func(t *testing.T) {
		step, stop := context.WithCancel(context.Background())
		defer stop()
		worker, store := drainDelivery(t, func(r *http.Request) (*http.Response, error) {
			trace := httptrace.ContextClientTrace(r.Context())
			if trace.GotFirstResponseByte != nil {
				trace.GotFirstResponseByte()
			}
			// Exercise the real Go header parser locally: the 103 is
			// complete, but the final header block has not arrived.
			br := bufio.NewReader(strings.NewReader("HTTP/1.1 103 Early Hints\r\nLink: </x>\r\n\r\n" +
				"HTTP/1.1 200 OK\r\nContent-Type: application/json"))
			interim, err := http.ReadResponse(br, r)
			if err != nil || interim.StatusCode != 103 {
				t.Fatal("fixture failed to parse interim headers")
			}
			if trace.Got1xxResponse != nil {
				_ = trace.Got1xxResponse(interim.StatusCode, nil)
			}
			if _, err := http.ReadResponse(br, r); err == nil {
				t.Fatal("fixture inadvertently provided final headers")
			}
			stop()
			select {
			case <-r.Context().Done():
				if !errors.Is(r.Context().Err(), context.Canceled) {
					t.Fatal("interim response delayed cancellation until deadline")
				}
			case <-time.After(time.Second):
				t.Fatal("interim or partial headers kept request alive after shutdown")
			}
			return nil, r.Context().Err()
		})
		if ok, err := worker.Once(step); !ok || err != nil {
			t.Fatalf("interim response was not fenced: %v %v", ok, err)
		}
		if store.claims != 1 || store.begins != 1 || len(store.results) != 1 ||
			store.results[0] != (Outcome{State: Unknown, Code: "ack_unknown"}) {
			t.Fatal("interim or incomplete headers invented a receipt or retry")
		}
	})

	t.Run("shutdown_wins_concurrent_final_header_observation", func(t *testing.T) {
		step, stop := context.WithCancel(context.Background())
		defer stop()
		worker, store := drainDelivery(t, func(r *http.Request) (*http.Response, error) {
			// The transport produces a final 200 only after shutdown has
			// already won. It may not arm or even enter the body parser.
			stop()
			return &http.Response{StatusCode: http.StatusOK, Body: &drainResponseBody{
				Reader:     strings.NewReader(`{"ok":true}`),
				beforeRead: func() { t.Fatal("late final headers started reading a body") },
			}}, nil
		})
		if ok, err := worker.Once(step); !ok || err != nil || len(store.results) != 1 ||
			store.results[0] != (Outcome{State: Unknown, Code: "ack_unknown"}) {
			t.Fatal("shutdown lost the final-header admission race")
		}
	})

	t.Run("partial_body_after_final_headers_stays_unknown", func(t *testing.T) {
		step, stop := context.WithCancel(context.Background())
		defer stop()
		worker, store := drainDelivery(t, func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: &drainResponseBody{
				Reader: strings.NewReader(`{"ok":true`), beforeRead: stop,
			}}, nil
		})
		if ok, err := worker.Once(step); !ok || err != nil {
			t.Fatalf("ambiguous delivery failed to finish a terminal disposition: %v %v", ok, err)
		}
		if store.claims != 1 || store.begins != 1 || len(store.results) != 1 ||
			store.results[0] != (Outcome{State: Unknown, Code: "ack_unknown"}) {
			t.Fatal("lost response was treated as an ACK or retry")
		}
	})
}
