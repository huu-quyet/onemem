// Command syncschema copies the event JSON schema from api/ into the Go module,
// which embeds it. It is the only writer of that copy.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type target struct {
	src string
	dst string
}

func main() {
	var (
		write = flag.Bool("write", false, "write generated files")
		check = flag.Bool("check", false, "fail if generated files are stale (default)")
		api   = flag.String("api", "api", "directory of the API contracts")
		out   = flag.String("out", "internal", "module internal directory")
	)
	flag.Parse()
	if *write && *check {
		fmt.Fprintln(os.Stderr, "syncschema: choose -write or -check, not both")
		os.Exit(2)
	}
	if !*write {
		*check = true
	}

	targets := []target{
		{
			src: filepath.Join(*api, "event-v1.schema.json"),
			dst: filepath.Join(*out, "domain", "event", "schema", "event-v1.schema.json"),
		},
	}

	failed := false
	for _, t := range targets {
		raw, err := os.ReadFile(t.src)
		if err != nil {
			fmt.Fprintf(os.Stderr, "syncschema: read %s: %v\n", t.src, err)
			os.Exit(1)
		}
		// Checkouts with core.autocrlf=true hold CRLF;
		// the copy is always LF so -check agrees across platforms.
		body := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if !strings.HasSuffix(body, "\n") {
			body += "\n"
		}

		if *write {
			if err := os.MkdirAll(filepath.Dir(t.dst), 0o755); err != nil {
				fmt.Fprintf(os.Stderr, "syncschema: mkdir %s: %v\n", filepath.Dir(t.dst), err)
				os.Exit(1)
			}
			if err := os.WriteFile(t.dst, []byte(body), 0o644); err != nil {
				fmt.Fprintf(os.Stderr, "syncschema: write %s: %v\n", t.dst, err)
				os.Exit(1)
			}
			fmt.Println("wrote", t.dst)
			continue
		}

		got, err := os.ReadFile(t.dst)
		if err != nil || strings.ReplaceAll(string(got), "\r\n", "\n") != body {
			failed = true
			fmt.Fprintf(os.Stderr, "syncschema: %s is stale; run make sync-schema\n", t.dst)
		}
	}
	if failed {
		os.Exit(1)
	}
}
