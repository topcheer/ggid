package email

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// smtpSessionReport is what the test server saw on one connection.
type smtpSessionReport struct {
	authAttempts int
	authRefused  int
	mailAccepted bool
}

// startPlainSMTP runs a minimal SMTP server on the loopback interface. It
// advertises AUTH PLAIN; when user is set, only that account may
// authenticate, and MAIL is accepted from anyone - authenticated or not -
// as a relay that merely offers authentication does.
func startPlainSMTP(t *testing.T, user, pass string) (host string, port int, reports <-chan smtpSessionReport) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	out := make(chan smtpSessionReport, 8)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go servePlainSMTP(conn, user, pass, out)
		}
	}()
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ = strconv.Atoi(portStr)
	return "127.0.0.1", port, out
}

func servePlainSMTP(conn net.Conn, user, pass string, out chan<- smtpSessionReport) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	report := smtpSessionReport{}
	br := bufio.NewReader(conn)
	fmt.Fprint(conn, "220 test ESMTP\r\n")
	inData := false
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			break
		}
		if inData {
			if strings.TrimRight(line, "\r\n") == "." {
				inData = false
				fmt.Fprint(conn, "250 queued\r\n")
			}
			continue
		}
		cmd := strings.TrimSpace(line)
		upper := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(upper, "EHLO"):
			fmt.Fprint(conn, "250-test\r\n250-AUTH PLAIN LOGIN\r\n250 OK\r\n")
		case strings.HasPrefix(upper, "AUTH PLAIN "):
			raw, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(cmd[len("AUTH PLAIN "):]))
			parts := strings.Split(string(raw), "\x00")
			if derr == nil && user != "" && len(parts) == 3 && parts[1] == user && parts[2] == pass {
				fmt.Fprint(conn, "235 ok\r\n")
			} else {
				report.authRefused++
				fmt.Fprint(conn, "535 authentication failed\r\n")
			}
			report.authAttempts++
		case strings.HasPrefix(upper, "MAIL FROM:"):
			report.mailAccepted = true
			fmt.Fprint(conn, "250 ok\r\n")
		case strings.HasPrefix(upper, "RCPT TO:"):
			fmt.Fprint(conn, "250 ok\r\n")
		case strings.HasPrefix(upper, "DATA"):
			inData = true
			fmt.Fprint(conn, "354 go ahead\r\n")
		case strings.HasPrefix(upper, "QUIT"):
			fmt.Fprint(conn, "221 bye\r\n")
			out <- report
			return
		default:
			fmt.Fprint(conn, "250 ok\r\n")
		}
	}
	out <- report
}

func sendTo(t *testing.T, host string, port int, cfg Config) error {
	t.Helper()
	cfg.Host, cfg.Port = host, port
	// The test server speaks plain SMTP on the loopback interface.
	cfg.TLSMode = "none"
	cfg.Timeout = 5 * time.Second
	return NewSMTPSender(cfg).Send(context.Background(), &Message{
		To: []string{"someone@example.com"}, Subject: "subject", TextBody: "body",
	})
}

func TestSMTPSender_AuthenticatesWithTheConfiguredAccount(t *testing.T) {
	host, port, reports := startPlainSMTP(t, "noreply", "mail-secret")
	err := sendTo(t, host, port, Config{Username: "noreply", Password: "mail-secret", From: "noreply@example.com"})
	if err != nil {
		t.Fatalf("send with the right account: %v", err)
	}
	report := <-reports
	if report.authAttempts != 1 || report.authRefused != 0 || !report.mailAccepted {
		t.Fatalf("server saw %+v, want one accepted login and a message", report)
	}

	if err := sendTo(t, host, port, Config{Username: "noreply", Password: "wrong", From: "noreply@example.com"}); err == nil {
		t.Fatal("a wrong password must fail the send")
	}
	if report := <-reports; report.authAttempts != 1 || report.authRefused != 1 || report.mailAccepted {
		t.Fatalf("server saw %+v, want a refused login and no message", report)
	}
}

func TestSMTPSender_WithoutAnAccountDoesNotAuthenticate(t *testing.T) {
	// A server that offers authentication and relays without it. Logging in
	// with empty credentials used to be attempted, and refused.
	host, port, reports := startPlainSMTP(t, "someone", "secret")
	if err := sendTo(t, host, port, Config{From: "noreply@example.com"}); err != nil {
		t.Fatalf("send without an account: %v", err)
	}
	report := <-reports
	if report.authAttempts != 0 || !report.mailAccepted {
		t.Fatalf("server saw %+v, want no login attempt and a message", report)
	}
}
