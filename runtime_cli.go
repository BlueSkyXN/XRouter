package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// executeRuntimeCommand always addresses a running Admin API. It never reports
// local file inspection as live server status or a completed runtime mutation.
func executeRuntimeCommand(command string, args []string, output io.Writer) error {
	fs := flag.NewFlagSet("runtime "+command, flag.ContinueOnError)
	fs.SetOutput(output)
	origin := fs.String("admin-url", getenvDefault("XROUTER_ADMIN_URL", "http://127.0.0.1:8081"), "Admin API origin")
	keyEnv := fs.String("admin-key-env", "XROUTER_ADMIN_KEY", "environment variable containing one admin token")
	file := fs.String("config", "", "new startup config to apply (bootstrap server/admin sections omitted)")
	expected := fs.String("expected-revision", "", "require the active runtime revision to match")
	dest := fs.String("output", "", "export output file (redacted; default stdout)")
	timeout := fs.Duration("timeout", 15*time.Second, "Admin HTTP request timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if *file == "" && fs.NArg() == 1 {
		*file = fs.Arg(0)
	}
	switch command {
	case "status", "apply", "rollback", "export":
	default:
		return fmt.Errorf("unsupported runtime command %q", command)
	}
	if *timeout <= 0 {
		return fmt.Errorf("timeout must be positive")
	}
	if command != "apply" && *file != "" {
		return fmt.Errorf("-config is only valid for runtime apply; status/export read the running server")
	}
	if command != "export" && *dest != "" {
		return fmt.Errorf("-output is only valid for runtime export")
	}
	u, err := url.Parse(*origin)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return fmt.Errorf("admin-url must be an http(s) origin without credentials, query or path")
	}
	key := strings.TrimSpace(os.Getenv(*keyEnv))
	if key == "" {
		return fmt.Errorf("admin token environment variable %q is empty", *keyEnv)
	}
	var data []byte
	method := http.MethodGet
	if command == "apply" {
		if *file == "" {
			return fmt.Errorf("runtime apply requires -config or a config file argument")
		}
		raw, err := readConfigFile(*file)
		if err != nil {
			return fmt.Errorf("read config: %w", err)
		}
		if result := NewManifestCompiler().Compile(raw, *file); result.Err != nil {
			return result.Err
		}
		var manifest map[string]json.RawMessage
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return err
		}
		// Bootstrap sections cannot be changed through the runtime API.
		delete(manifest, "server")
		delete(manifest, "admin")
		data, err = json.Marshal(map[string]any{"manifest": manifest, "expected_active_revision": *expected})
		if err != nil {
			return err
		}
		method = http.MethodPost
	} else if command == "rollback" {
		data, _ = json.Marshal(map[string]string{"expected_active_revision": *expected})
		method = http.MethodPost
	}
	req, err := http.NewRequest(method, strings.TrimRight(*origin, "/")+"/admin/v1/runtime/"+command, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: *timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Admin API request failed: %w", err)
	}
	defer res.Body.Close()
	raw, err := readLimitedResponseBody(res.Body, maxConfigBytes)
	if err != nil {
		return fmt.Errorf("read Admin response: %w", err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("Admin API returned HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	if !json.Valid(raw) {
		return fmt.Errorf("Admin API returned a non-JSON response")
	}
	if *dest != "" {
		if err := writeAtomicFile(*dest, append(raw, '\n')); err != nil {
			return fmt.Errorf("write export: %w", err)
		}
		_, err = fmt.Fprintf(output, "Redacted running configuration exported to %s\n", *dest)
		return err
	}
	_, err = fmt.Fprintln(output, string(raw))
	return err
}
