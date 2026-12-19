// Команда tickets показывает заявки и вызывает инструменты так, как их вызывает агент.
//
//	go run ./cmd/tickets list
//	go run ./cmd/tickets tool get_ticket_status '{"ticket_id": "TCK-1002"}'
//	go run ./cmd/tickets -user other-user tool get_ticket_status '{"ticket_id": "TCK-1002"}'
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strings"

	"github.com/cloudwego/eino/components/tool"

	"service-desk-agent/internal/config"
	"service-desk-agent/internal/db"
	"service-desk-agent/internal/session"
	"service-desk-agent/internal/tickets"
)

const usage = `usage:
  tickets [-user demo-user] list
  tickets [-user demo-user] tool <get_ticket_status|create_ticket|escalate_to_human> '<json>'`

func main() {
	user := flag.String("user", "demo-user", "от чьего имени работать")
	flag.Parse()
	if err := run(*user, flag.Args()); err != nil {
		log.Fatal(err)
	}
}

func run(user string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%s", usage)
	}
	ctx := session.With(context.Background(), session.Info{UserID: user, SessionID: "cli"})

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DB.URL)
	if err != nil {
		return err
	}
	defer pool.Close()
	repo := tickets.NewRepo(pool)

	switch args[0] {
	case "list":
		list, err := repo.ListByUser(ctx, user, 50)
		if err != nil {
			return err
		}
		for _, t := range list {
			esc := ""
			if t.Escalated {
				esc = " [эскалирована]"
			}
			fmt.Printf("%-9s %-17s %-8s %-3s %s%s\n", t.Key(), t.Status, t.Priority, t.Assignee, t.Title, esc)
		}
		return nil
	case "tool":
		if len(args) != 3 {
			return fmt.Errorf("%s", usage)
		}
		tools, err := tickets.NewTools(repo)
		if err != nil {
			return err
		}
		for _, bt := range tools {
			info, err := bt.Info(ctx)
			if err != nil {
				return err
			}
			if info.Name == args[1] {
				out, err := bt.(tool.InvokableTool).InvokableRun(ctx, args[2])
				if err != nil {
					return err
				}
				fmt.Println(out)
				return nil
			}
		}
		return fmt.Errorf("unknown tool %q", args[1])
	default:
		return fmt.Errorf("unknown command %q\n%s", strings.Join(args, " "), usage)
	}
}
