package mailer

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"

	"boardarchives-backend/internal/usecase"
)

func TestSend(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	received := make(chan string, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var all strings.Builder
		fmt.Fprint(conn, "220 test\r\n")
		data := false
		for lines := bufio.NewScanner(conn); lines.Scan(); {
			line := lines.Text()
			all.WriteString(line + "\n")
			switch {
			case data && line != ".":
			case line == "DATA":
				data = true
				fmt.Fprint(conn, "354 go\r\n")
			case line == "QUIT":
				fmt.Fprint(conn, "221 bye\r\n")
				received <- all.String()
				return
			default:
				data = false
				fmt.Fprint(conn, "250 ok\r\n")
			}
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	s := SMTP{Host: host, Port: port, From: "Board Archives <noreply@site.test>"}
	err = s.Send(context.Background(), usecase.Email{To: []string{"a@site.test", "b@site.test"}, Subject: "2 vidéos", Body: "Résumé\n"})
	if err != nil {
		t.Fatal(err)
	}
	got := <-received
	for _, want := range []string{"MAIL FROM:<noreply@site.test>", "RCPT TO:<a@site.test>", "RCPT TO:<b@site.test>", "Subject: =?utf-8?q?2_vid=C3=A9os?=", "R=C3=A9sum=C3=A9"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
