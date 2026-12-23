package iceroot

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func submitTestSetup(t *testing.T) (*tnEnv, IDSignedTransaction, []byte, []byte, []byte) {
	t.Helper()
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob := e.account("submit failover alice"), e.account("submit failover bob")
	draft := e.mustDraft(e.chain.DraftTransfer(ctx, alice.Address, 8, []IDRecipient{{Address: bob.Address, Amount: "1"}}, e.opts()))
	signed, err := draft.Sign(ctx, IDSigner{Account: alice})
	if err != nil {
		t.Fatal(err)
	}
	cfg := testnetConfiguration(t, tnGenesis)
	fees := tnFile(t, "network-fees.testnet.answer.json")
	verdict, err := json.Marshal(map[string]any{
		"accepted":  []any{},
		"broadcast": []any{},
		"excess":    []any{},
		"invalid": []any{map[string]any{
			"index":                  0,
			"transaction_identifier": map[string]any{"hash": signed.ID},
			"error": map[string]any{
				"code":      3000,
				"message":   "transaction_refused",
				"retriable": false,
				"details":   map[string]any{"refusal": "already_in_pool"},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e, signed, cfg, fees, verdict
}

func submitRelayHandler(cfg, fees []byte, submitCount *atomic.Int32, submitHandler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/api") {
		case "/network/configuration":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cfg)
		case "/network/fees":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(fees)
		case "/transaction/submit":
			submitCount.Add(1)
			submitHandler(w, r)
		default:
			http.NotFound(w, r)
		}
	}
}

func startSubmitRelay(t *testing.T, cfg, fees []byte, submitCount *atomic.Int32, submitHandler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(submitRelayHandler(cfg, fees, submitCount, submitHandler))
	t.Cleanup(server.Close)
	return server
}

func connectMultiRelay(t *testing.T, s *SDK, opts TransportOptions, urls ...string) (*IDRelay, *Transport) {
	t.Helper()
	ctx := t.Context()
	profile := NewIDDevnet(IDDevnetOptions{Relays: urls, ChainID: "17668", GenesisHash: tnGenesis})
	chain, err := s.LoadIDChain(ctx, profile, testnetNetwork(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chain.Release(context.Background()) })
	transport := transportOf(t, s, opts, urls...)
	relay, err := chain.ConnectRelay(ctx, transport)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Release(context.Background()) })
	return relay, transport
}

// Submit asks the next relay only when the first certainly did not take the transactions (no
// connection could be made, another chain, a node that did not read them, or persistent HTTP 429).
// Any uncertain failure
// is returned at once without asking another relay, while reads keep their failover.
func TestSubmitFailoverPolicy(t *testing.T) {
	e, signed, cfg, fees, alreadyInPool := submitTestSetup(t)
	ctx := t.Context()

	writeReply := func(status int, contentType, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			if status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "3600")
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}

	gatewayHTML := "<html><h1>504 Gateway Timeout</h1></html>"
	unavailable503 := `{"code":6001,"message":"unavailable","retriable":true}`
	syncing := `{"code":4000,"message":"node_syncing","retriable":true}`

	t.Run("uncertain failures return immediately without asking next relay", func(t *testing.T) {
		deadTarget := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		deadURL := deadTarget.URL + "/api/transaction/submit"
		deadTarget.Close()

		unblockTimeout := make(chan struct{})
		cases := []struct {
			name        string
			handler     http.HandlerFunc
			opts        TransportOptions
			wantCode    string
			wantNode    uint32
			fastBackoff bool
		}{
			{
				name: "dropped connection after request",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						_ = conn.Close()
					}
				},
				wantCode: "NodeUnavailable",
			},
			{
				name: "dropped connection mid-body",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Content-Length", "100")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"accepted":`))
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					conn, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						_ = conn.Close()
					}
				},
				wantCode: "NodeUnavailable",
			},
			{
				name: "client timeout waiting for answer",
				handler: func(w http.ResponseWriter, r *http.Request) {
					select {
					case <-r.Context().Done():
					case <-unblockTimeout:
					}
				},
				opts:     TransportOptions{HTTP: &http.Client{Timeout: 80 * time.Millisecond}},
				wantCode: "NodeUnavailable",
			},
			{
				name:     "node 503 unavailable",
				handler:  writeReply(http.StatusServiceUnavailable, "application/json", unavailable503),
				wantCode: "Node",
				wantNode: 6001,
			},
			{
				name:     "node_syncing with another status",
				handler:  writeReply(http.StatusInternalServerError, "application/json", syncing),
				wantCode: "BadResponse",
			},
			{
				name:     "proxy 504 HTML",
				handler:  writeReply(http.StatusGatewayTimeout, "text/html", gatewayHTML),
				wantCode: "BadResponse",
			},
			{
				name:     "truncated 200 JSON",
				handler:  writeReply(http.StatusOK, "application/json", `{"accepted":`),
				wantCode: "BadResponse",
			},
			{
				name:     "empty 422 missing verdicts",
				handler:  writeReply(http.StatusUnprocessableEntity, "application/json", `{"accepted":[],"broadcast":[],"excess":[],"invalid":[]}`),
				wantCode: "BadResponse",
			},
			{
				name:     "non-UTF-8 200 body",
				handler:  writeReply(http.StatusOK, "application/json", string([]byte{0xff, 0xfe})),
				wantCode: "BadResponse",
			},
			{
				name: "HTTP 302 redirect",
				handler: func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, deadURL, http.StatusFound)
				},
				wantCode: "NodeUnavailable",
			},
			{
				name: "custom doer follows 307 redirect to closed port",
				handler: func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, deadURL, http.StatusTemporaryRedirect)
				},
				opts: TransportOptions{HTTP: doerFunc(func(req *http.Request) (*http.Response, error) {
					return http.DefaultClient.Do(req)
				})},
				wantCode: "NodeUnavailable",
			},
			{
				name: "oversized response body",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Length", strconv.FormatInt((8<<20)+1, 10))
					w.WriteHeader(http.StatusOK)
				},
				wantCode: "NodeUnavailable",
			},
			{
				name: "opaque custom doer error",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					t.Errorf("opaque doer should not have reached relay one")
				},
				opts: TransportOptions{HTTP: func() HTTPDoer {
					var submits atomic.Int32
					return doerFunc(func(req *http.Request) (*http.Response, error) {
						if strings.HasSuffix(req.URL.Path, "/transaction/submit") && submits.Add(1) == 1 {
							return nil, errors.New("custom transport failure")
						}
						return http.DefaultClient.Do(req)
					})
				}()},
				wantCode: "NodeUnavailable",
			},
			{
				name: "429 retry then dropped connection on same relay",
				handler: func() http.HandlerFunc {
					var calls atomic.Int32
					return func(w http.ResponseWriter, _ *http.Request) {
						if calls.Add(1) == 1 {
							w.Header().Set("Retry-After", "1")
							w.WriteHeader(http.StatusTooManyRequests)
							return
						}
						conn, _, err := w.(http.Hijacker).Hijack()
						if err == nil {
							_ = conn.Close()
						}
					}
				}(),
				wantCode:    "NodeUnavailable",
				fastBackoff: true,
			},
			{
				// net/http repeats a request with this header by itself when a kept connection is
				// lost. The repetition cannot connect, but the first request was written.
				name: "lost connection of a request the HTTP client repeats",
				handler: func(w http.ResponseWriter, r *http.Request) {
					_ = r.Context().Value(http.ServerContextKey).(*http.Server).Close()
				},
				opts:     TransportOptions{Headers: http.Header{"Idempotency-Key": {"1"}}},
				wantCode: "NodeUnavailable",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var firstAsked, secondAsked atomic.Int32
				one := startSubmitRelay(t, cfg, fees, &firstAsked, tc.handler)
				if tc.name == "client timeout waiting for answer" {
					t.Cleanup(func() { close(unblockTimeout) })
				}
				two := startSubmitRelay(t, cfg, fees, &secondAsked, writeReply(http.StatusUnprocessableEntity, "application/json", string(alreadyInPool)))
				relay, transport := connectMultiRelay(t, e.s, tc.opts, one.URL+"/api", two.URL+"/api")
				if tc.fastBackoff {
					transport.pause = func(context.Context, time.Duration) error { return nil }
				}

				answer, err := relay.Submit(ctx, transport, signed)
				if errorCode(err) != tc.wantCode {
					t.Fatalf("Submit error = %v (code %q), want code %q (answer %s)", err, errorCode(err), tc.wantCode, answer)
				}
				if tc.wantNode != 0 {
					var sdkErr *Error
					if !errors.As(err, &sdkErr) {
						t.Fatalf("expected *Error, got %v", err)
					}
					details, ok := sdkErr.NodeDetails()
					if !ok || details.Code != tc.wantNode {
						t.Fatalf("NodeDetails = (%v, %+v), want code %d", ok, details, tc.wantNode)
					}
				}
				if secondAsked.Load() != 0 {
					t.Fatalf("second relay was asked %d times, want 0", secondAsked.Load())
				}
			})
		}
	})

	t.Run("direct Raw and Read submit follow the same rule", func(t *testing.T) {
		var firstAsked, secondAsked atomic.Int32
		one := startSubmitRelay(t, cfg, fees, &firstAsked, writeReply(http.StatusServiceUnavailable, "application/json", unavailable503))
		two := startSubmitRelay(t, cfg, fees, &secondAsked, writeReply(http.StatusUnprocessableEntity, "application/json", string(alreadyInPool)))
		relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, one.URL+"/api", two.URL+"/api")
		args := map[string]any{"transactions": []string{hexOf(signed.Bytes)}}

		if _, body, err := relay.Raw(ctx, transport, "submit", args); errorCode(err) != "Node" || string(body) != unavailable503 {
			t.Fatalf("Raw submit: err=%v body=%s", err, body)
		}
		if _, err := relay.Read(ctx, transport, "submit", args); errorCode(err) != "Node" {
			t.Fatalf("Read submit: err=%v", err)
		}
		if secondAsked.Load() != 0 {
			t.Fatalf("second relay asked %d times on direct Raw/Read submit, want 0", secondAsked.Load())
		}
	})

	t.Run("certain unsent failures still move to the next relay", func(t *testing.T) {
		t.Run("first relay unreachable", func(t *testing.T) {
			var firstAsked, secondAsked atomic.Int32
			one := startSubmitRelay(t, cfg, fees, &firstAsked, writeReply(http.StatusOK, "application/json", `{}`))
			two := startSubmitRelay(t, cfg, fees, &secondAsked, writeReply(http.StatusUnprocessableEntity, "application/json", string(alreadyInPool)))
			relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, one.URL+"/api", two.URL+"/api")
			one.Close()

			answer, err := relay.Submit(ctx, transport, signed)
			if err != nil || secondAsked.Load() != 1 || !strings.Contains(string(answer), "already_in_pool") {
				t.Fatalf("unreachable first relay: err=%v second=%d answer=%s", err, secondAsked.Load(), answer)
			}
		})

		for name, reply := range map[string]http.HandlerFunc{
			"node_syncing":  writeReply(http.StatusServiceUnavailable, "application/json", syncing),
			"not_supported": writeReply(http.StatusNotImplemented, "application/json", `{"code":5003,"message":"not_supported","retriable":false}`),
		} {
			t.Run("first relay answers "+name, func(t *testing.T) {
				var firstAsked, secondAsked atomic.Int32
				one := startSubmitRelay(t, cfg, fees, &firstAsked, reply)
				two := startSubmitRelay(t, cfg, fees, &secondAsked, writeReply(http.StatusUnprocessableEntity, "application/json", string(alreadyInPool)))
				relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, one.URL+"/api", two.URL+"/api")

				answer, err := relay.Submit(ctx, transport, signed)
				if err != nil || firstAsked.Load() != 1 || secondAsked.Load() != 1 || !strings.Contains(string(answer), "already_in_pool") {
					t.Fatalf("%s: err=%v first=%d second=%d answer=%s", name, err, firstAsked.Load(), secondAsked.Load(), answer)
				}
			})
		}

		t.Run("no relay reads the transactions", func(t *testing.T) {
			for _, relays := range []int{1, 2} {
				var asked atomic.Int32
				var urls []string
				for range relays {
					urls = append(urls, startSubmitRelay(t, cfg, fees, &asked, writeReply(http.StatusServiceUnavailable, "application/json", syncing)).URL+"/api")
				}
				relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, urls...)
				_, body, err := relay.Raw(ctx, transport, "submit", map[string]any{"transactions": []string{hexOf(signed.Bytes)}})
				if errorCode(err) != "Node" || string(body) != syncing || asked.Load() != int32(relays) {
					t.Fatalf("%d relays: err=%v asked=%d body=%s", relays, err, asked.Load(), body)
				}
			}
		})

		// The first relay's port still takes connections, but the TLS handshake fails or gets no
		// answer, so no request can be written.
		for _, down := range []string{"fails", "gets no answer"} {
			t.Run("first relay's TLS handshake "+down, func(t *testing.T) {
				var firstAsked, secondAsked atomic.Int32
				var broken atomic.Bool
				unblock := make(chan struct{})
				one := httptest.NewUnstartedServer(submitRelayHandler(cfg, fees, &firstAsked, writeReply(http.StatusUnprocessableEntity, "application/json", string(alreadyInPool))))
				one.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
					if !broken.Load() {
						return nil, nil
					}
					if down == "gets no answer" {
						<-unblock
					}
					return nil, errors.New("no handshake")
				}}
				one.StartTLS()
				t.Cleanup(one.Close)
				t.Cleanup(func() { close(unblock) })
				two := startSubmitRelay(t, cfg, fees, &secondAsked, writeReply(http.StatusUnprocessableEntity, "application/json", string(alreadyInPool)))
				client := one.Client()
				client.Timeout = 500 * time.Millisecond
				client.Transport.(*http.Transport).DisableKeepAlives = true
				relay, transport := connectMultiRelay(t, e.s, TransportOptions{HTTP: client}, one.URL+"/api", two.URL+"/api")

				broken.Store(true)
				answer, err := relay.Submit(ctx, transport, signed)
				if err != nil || firstAsked.Load() != 0 || secondAsked.Load() != 1 || !strings.Contains(string(answer), "already_in_pool") {
					t.Fatalf("no handshake: err=%v first=%d second=%d answer=%s", err, firstAsked.Load(), secondAsked.Load(), answer)
				}
				// Once it works again, the first relay is asked first again.
				broken.Store(false)
				if _, err := relay.Submit(ctx, transport, signed); err != nil || firstAsked.Load() != 1 || secondAsked.Load() != 1 {
					t.Fatalf("handshake again: err=%v first=%d second=%d", err, firstAsked.Load(), secondAsked.Load())
				}
			})
		}

		t.Run("first relay stays rate limited with long Retry-After", func(t *testing.T) {
			var firstAsked, secondAsked atomic.Int32
			one := startSubmitRelay(t, cfg, fees, &firstAsked, writeReply(http.StatusTooManyRequests, "text/html", gatewayHTML))
			two := startSubmitRelay(t, cfg, fees, &secondAsked, writeReply(http.StatusUnprocessableEntity, "application/json", string(alreadyInPool)))
			relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, one.URL+"/api", two.URL+"/api")

			answer, err := relay.Submit(ctx, transport, signed)
			if err != nil || firstAsked.Load() != 1 || secondAsked.Load() != 1 || !strings.Contains(string(answer), "already_in_pool") {
				t.Fatalf("rate-limited first relay: err=%v first=%d second=%d answer=%s", err, firstAsked.Load(), secondAsked.Load(), answer)
			}
		})

		t.Run("first relay exhausts 429 retries", func(t *testing.T) {
			var firstAsked, secondAsked atomic.Int32
			one := startSubmitRelay(t, cfg, fees, &firstAsked, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
			})
			two := startSubmitRelay(t, cfg, fees, &secondAsked, writeReply(http.StatusUnprocessableEntity, "application/json", string(alreadyInPool)))
			relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, one.URL+"/api", two.URL+"/api")
			transport.pause = func(context.Context, time.Duration) error { return nil }

			answer, err := relay.Submit(ctx, transport, signed)
			if err != nil || firstAsked.Load() != 4 || secondAsked.Load() != 1 || !strings.Contains(string(answer), "already_in_pool") {
				t.Fatalf("exhausted 429 retries: err=%v first=%d second=%d answer=%s", err, firstAsked.Load(), secondAsked.Load(), answer)
			}
		})

		t.Run("wrong-chain relay is skipped without submitting to it", func(t *testing.T) {
			var firstAsked, impostorAsked, thirdAsked atomic.Int32
			one := startSubmitRelay(t, cfg, fees, &firstAsked, writeReply(http.StatusOK, "application/json", `{}`))
			impostor := startSubmitRelay(t, testnetConfiguration(t, otherGenesis), fees, &impostorAsked, writeReply(http.StatusOK, "application/json", `{}`))
			three := startSubmitRelay(t, cfg, fees, &thirdAsked, writeReply(http.StatusUnprocessableEntity, "application/json", string(alreadyInPool)))
			relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, one.URL+"/api", impostor.URL+"/api", three.URL+"/api")
			one.Close()

			answer, err := relay.Submit(ctx, transport, signed)
			if err != nil || impostorAsked.Load() != 0 || thirdAsked.Load() != 1 || !strings.Contains(string(answer), "already_in_pool") {
				t.Fatalf("wrong-chain skip: err=%v impostor=%d third=%d answer=%s", err, impostorAsked.Load(), thirdAsked.Load(), answer)
			}
		})

		t.Run("first relay returns 429 then closes before retry", func(t *testing.T) {
			var firstAsked, secondAsked atomic.Int32
			var one *httptest.Server
			one = startSubmitRelay(t, cfg, fees, &firstAsked, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
			})
			two := startSubmitRelay(t, cfg, fees, &secondAsked, writeReply(http.StatusUnprocessableEntity, "application/json", string(alreadyInPool)))
			relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, one.URL+"/api", two.URL+"/api")
			transport.pause = func(context.Context, time.Duration) error {
				one.Close()
				return nil
			}

			answer, err := relay.Submit(ctx, transport, signed)
			if err != nil || firstAsked.Load() != 1 || secondAsked.Load() != 1 || !strings.Contains(string(answer), "already_in_pool") {
				t.Fatalf("429 then close: err=%v first=%d second=%d answer=%s", err, firstAsked.Load(), secondAsked.Load(), answer)
			}
		})
	})

	t.Run("reads keep failing over on the same relay", func(t *testing.T) {
		var mode atomic.Value
		mode.Store("503")
		var secondFees atomic.Int32
		one := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch strings.TrimPrefix(r.URL.Path, "/api") {
			case "/network/configuration":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(cfg)
			case "/network/fees":
				switch mode.Load().(string) {
				case "drop":
					conn, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						_ = conn.Close()
					}
				case "503":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(unavailable503))
				case "redirect":
					http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusFound)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(one.Close)
		two := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch strings.TrimPrefix(r.URL.Path, "/api") {
			case "/network/configuration":
				_, _ = w.Write(cfg)
			case "/network/fees":
				secondFees.Add(1)
				_, _ = w.Write(fees)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(two.Close)

		relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, one.URL+"/api", two.URL+"/api")
		for i, kind := range []string{"drop", "503", "redirect"} {
			mode.Store(kind)
			if _, err := relay.Read(ctx, transport, "networkFees", nil); err != nil {
				t.Fatalf("read failover on %s: %v", kind, err)
			}
			if secondFees.Load() != int32(i+1) {
				t.Fatalf("read failover on %s: second relay fees=%d, want %d", kind, secondFees.Load(), i+1)
			}
		}
	})
}

func TestSubmitConcurrentWithRelease(t *testing.T) {
	e, signed, cfg, fees, _ := submitTestSetup(t)
	ctx := t.Context()
	accepted, err := json.Marshal(map[string]any{
		"accepted":  []any{map[string]any{"hash": signed.ID}},
		"broadcast": []any{map[string]any{"hash": signed.ID}},
		"excess":    []any{},
		"invalid":   []any{},
	})
	if err != nil {
		t.Fatal(err)
	}

	var firstAsked, secondAsked atomic.Int32
	one := startSubmitRelay(t, cfg, fees, &firstAsked, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(accepted)
	})
	two := startSubmitRelay(t, cfg, fees, &secondAsked, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(accepted)
	})

	// After release, Submit returns InvalidArgument without contacting any relay.
	relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, one.URL+"/api", two.URL+"/api")
	if err := relay.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := relay.Submit(ctx, transport, signed); errorCode(err) != "InvalidArgument" {
		t.Fatalf("Submit after release = %v, want InvalidArgument", err)
	}
	if firstAsked.Load() != 0 || secondAsked.Load() != 0 {
		t.Fatalf("released relay sent submit requests: first=%d second=%d", firstAsked.Load(), secondAsked.Load())
	}

	// Concurrent Submit and Release calls stay race-free.
	for range 4 {
		relay, transport := connectMultiRelay(t, e.s, TransportOptions{}, one.URL+"/api", two.URL+"/api")
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, err := relay.Submit(ctx, transport, signed); err != nil && errorCode(err) != "InvalidArgument" {
					t.Errorf("concurrent Submit returned unexpected error: %v", err)
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := relay.Release(ctx); err != nil {
				t.Errorf("concurrent Release: %v", err)
			}
		}()
		close(start)
		wg.Wait()
	}
}

// Low-level Transport.Send follows the same rule for /transaction/submit: uncertain outcomes
// return the first relay's error or 5xx answer immediately without asking the next relay, while
// unreachable dial failures, a syncing node and persistent HTTP 429 still move to the next relay,
// and reads keep normal failover.
func TestSubmitViaTransportSendFollowsSameRule(t *testing.T) {
	s := testSDK(t)
	ctx := t.Context()
	body := `{"network_identifier":{"blockchain":"iceroot","network":"testnet"},"transactions":["00"]}`
	submitReq := NodeRequest{
		Method:  http.MethodPost,
		Target:  "/transaction/submit",
		Body:    &body,
		Headers: [][2]string{{"Content-Type", "application/json"}},
	}
	alreadyInPool := `{"accepted":[],"broadcast":[],"excess":[],"invalid":[{"index":0,"error":{"code":3000,"message":"transaction_refused","retriable":false,"details":{"refusal":"already_in_pool"}}}]}`

	t.Run("uncertain failures do not ask the second relay", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			target     string
			handler    http.HandlerFunc
			wantStatus uint16
			wantCode   string
		}{
			{
				name:   "dropped connection",
				target: "/transaction/submit",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						_ = conn.Close()
					}
				},
				wantCode: "NodeUnavailable",
			},
			{
				name:   "HTTP 503 server error",
				target: "/transaction/submit",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"code":6001,"message":"unavailable","retriable":true}`))
				},
				wantStatus: http.StatusServiceUnavailable,
			},
			{
				name:   "HTTP 504 with query string",
				target: "/transaction/submit?retry=0",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/html")
					w.WriteHeader(http.StatusGatewayTimeout)
					_, _ = w.Write([]byte("<html>504</html>"))
				},
				wantStatus: http.StatusGatewayTimeout,
			},
			{
				name:   "HTTP 302 redirect",
				target: "/transaction/submit",
				handler: func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusFound)
				},
				wantCode: "NodeUnavailable",
			},
			{
				name:   "oversized body",
				target: "/transaction/submit",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Length", strconv.FormatInt((8<<20)+1, 10))
					w.WriteHeader(http.StatusOK)
				},
				wantCode: "NodeUnavailable",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var secondAsked atomic.Int32
				one := httptest.NewServer(tc.handler)
				t.Cleanup(one.Close)
				two := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					secondAsked.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(alreadyInPool))
				}))
				t.Cleanup(two.Close)

				transport := transportOf(t, s, TransportOptions{}, one.URL+"/api", two.URL+"/api")
				req := submitReq
				req.Target = tc.target
				res, err := transport.Send(ctx, req)
				if tc.wantCode != "" {
					if errorCode(err) != tc.wantCode {
						t.Fatalf("Send error = %v (code %q), want %q (status %d body %s)", err, errorCode(err), tc.wantCode, res.Status, res.Body)
					}
				} else if err != nil || res.Status != tc.wantStatus {
					t.Fatalf("Send = (status %d, err %v), want status %d, nil", res.Status, err, tc.wantStatus)
				}
				if secondAsked.Load() != 0 {
					t.Fatalf("second relay was asked %d times, want 0", secondAsked.Load())
				}
			})
		}
	})

	t.Run("unreachable, syncing or rate-limited relay still moves to the second relay", func(t *testing.T) {
		for _, mode := range []string{"unreachable", "syncing", "rate-limited"} {
			t.Run(mode, func(t *testing.T) {
				var secondAsked atomic.Int32
				one := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if mode == "syncing" {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte(`{"code":4000,"message":"node_syncing","retriable":true}`))
						return
					}
					w.Header().Set("Retry-After", "3600")
					w.WriteHeader(http.StatusTooManyRequests)
				}))
				t.Cleanup(one.Close)
				two := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					secondAsked.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(alreadyInPool))
				}))
				t.Cleanup(two.Close)

				transport := transportOf(t, s, TransportOptions{}, one.URL+"/api", two.URL+"/api")
				if mode == "unreachable" {
					one.Close()
				}
				res, err := transport.Send(ctx, submitReq)
				if err != nil || res.Status != http.StatusUnprocessableEntity || secondAsked.Load() != 1 {
					t.Fatalf("%s: status=%d err=%v second=%d", mode, res.Status, err, secondAsked.Load())
				}
			})
		}
	})

	t.Run("non-submit POST read still fails over on 503", func(t *testing.T) {
		var secondAsked atomic.Int32
		one := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(one.Close)
		two := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			secondAsked.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		t.Cleanup(two.Close)

		transport := transportOf(t, s, TransportOptions{}, one.URL+"/api", two.URL+"/api")
		readBody := `{}`
		res, err := transport.Send(ctx, NodeRequest{Method: http.MethodPost, Target: "/finality/status", Body: &readBody})
		if err != nil || res.Status != http.StatusOK || secondAsked.Load() != 1 {
			t.Fatalf("read failover: status=%d err=%v second=%d", res.Status, err, secondAsked.Load())
		}
	})
}
