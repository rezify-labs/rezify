// Command rezify-fakes runs fake FCM, APNs, Web Push, HMS, Xiaomi, OPPO, vivo and Honor servers for local and load tests.
// Never point a production Rezify at it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rezify-labs/rezify/test/fakeproviders"
)

func main() {
	fcmAddr := flag.String("fcm-addr", "127.0.0.1:9001", "fake FCM listen address (HTTP)")
	apnsAddr := flag.String("apns-addr", "127.0.0.1:9002", "fake APNs listen address (HTTPS, HTTP/2, self-signed)")
	wpAddr := flag.String("webpush-addr", "127.0.0.1:9003", "fake Web Push listen address (HTTP)")
	hmsAddr := flag.String("hms-addr", "127.0.0.1:9004", "fake HMS listen address (HTTP; token endpoint /oauth2/v3/token)")
	hmsApp := flag.String("hms-app", "10001", "HMS app and client id the fake accepts")
	hmsSecret := flag.String("hms-secret", "rezify-load", "HMS client secret the fake accepts")
	oemAddr := flag.String("oem-addr", "127.0.0.1:9005", "fake Xiaomi, OPPO, vivo and Honor listen address (HTTP, one server)")
	project := flag.String("fcm-project", "rezify-load", "Firebase project id the fake FCM accepts")
	latency := flag.Duration("latency", 0, "latency added to every request")
	failRate := flag.Float64("failure-rate", 0, "share of requests answered with 503 (0..1)")
	rps := flag.Float64("rate", 0, "requests per second before 429 (0 = unlimited)")
	burst := flag.Int("burst", 100, "rate limit burst")
	flag.Parse()

	b := fakeproviders.Behavior{Latency: *latency, FailureRate: *failRate, RatePerSec: *rps, Burst: *burst}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listen := func(addr string) net.Listener {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
		if err != nil {
			fmt.Fprintln(os.Stderr, "rezify-fakes:", err)
			os.Exit(1)
		}
		return ln
	}
	plain := func(addr string, h http.Handler) *http.Server {
		s := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
		ln := listen(addr)
		go func() {
			if err := s.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintln(os.Stderr, "rezify-fakes:", err)
				os.Exit(1)
			}
		}()
		return s
	}
	fcm := plain(*fcmAddr, fakeproviders.NewFCM(*project, b).Handler())
	wp := plain(*wpAddr, fakeproviders.NewWebPush(b).Handler())
	hmsSrv := plain(*hmsAddr, fakeproviders.NewHMS(*hmsApp, *hmsApp, *hmsSecret, b).Handler())
	// Their paths do not overlap, so one server serves all four.
	oem := http.NewServeMux()
	oem.Handle("/v3/message/", fakeproviders.NewXiaomi(*hmsSecret, "com.rezify.load", b).Handler())
	oem.Handle("/server/v1/", fakeproviders.NewOPPO("rezify-load", *hmsSecret, b).Handler())
	oem.Handle("/message/", fakeproviders.NewVivo(*hmsApp, "rezify-load", *hmsSecret, b).Handler())
	honorFake := fakeproviders.NewHonor(*hmsApp, *hmsApp, *hmsSecret, b).Handler()
	oem.Handle("/auth/token", honorFake)
	oem.Handle("/api/v1/", honorFake)
	oemSrv := plain(*oemAddr, oem)

	// APNs needs TLS + HTTP/2; httptest's built-in self-signed certificate is enough for a fake.
	apns := httptest.NewUnstartedServer(fakeproviders.NewAPNs(b).Handler())
	_ = apns.Listener.Close()
	apns.Listener = listen(*apnsAddr)
	apns.EnableHTTP2 = true
	apns.Config.ReadHeaderTimeout = 5 * time.Second
	apns.Config.ReadTimeout = 30 * time.Second
	apns.Config.WriteTimeout = 30 * time.Second
	apns.Config.IdleTimeout = 120 * time.Second
	apns.StartTLS()

	fmt.Printf("fake FCM      http://%s (project %q, token endpoint /token)\n", *fcmAddr, *project)
	fmt.Printf("fake APNs     %s (self-signed TLS, HTTP/2)\n", apns.URL)
	fmt.Printf("fake WebPush  http://%s/push/{subscription}\n", *wpAddr)
	fmt.Printf("fake HMS      http://%s (app and client %q)\n", *hmsAddr, *hmsApp)
	fmt.Printf("fake OEMs     http://%s (Xiaomi package com.rezify.load; OPPO and vivo key rezify-load; vivo and Honor app %q; secrets as -hms-secret)\n", *oemAddr, *hmsApp)

	<-ctx.Done()
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = fcm.Shutdown(sctx)
	_ = wp.Shutdown(sctx)
	_ = hmsSrv.Shutdown(sctx)
	_ = oemSrv.Shutdown(sctx)
	apns.Close()
}
