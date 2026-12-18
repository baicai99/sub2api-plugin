package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"
)

type cliConfig struct {
	hostURL  string
	token    string
	apiKey   string
	ctlToken string
	asJSON   bool
}

type apiEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Reason  string          `json:"reason,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	cfg := cliConfig{
		hostURL:  envOrDefault("S2P_HOST_URL", "http://127.0.0.1:8088"),
		token:    strings.TrimSpace(os.Getenv("S2P_ADMIN_TOKEN")),
		apiKey:   strings.TrimSpace(os.Getenv("S2P_ADMIN_API_KEY")),
		ctlToken: strings.TrimSpace(os.Getenv("S2P_CTL_TOKEN")),
	}
	if cfg.ctlToken == "" {
		cfg.ctlToken = strings.TrimSpace(os.Getenv("PLUGIN_CTL_TOKEN"))
	}

	root := flag.NewFlagSet("s2pctl", flag.ContinueOnError)
	root.StringVar(&cfg.hostURL, "url", cfg.hostURL, "sub2api-plugin-host base URL (env S2P_HOST_URL)")
	root.StringVar(&cfg.token, "token", cfg.token, "Sub2API admin Bearer JWT (env S2P_ADMIN_TOKEN)")
	root.StringVar(&cfg.apiKey, "api-key", cfg.apiKey, "Sub2API admin x-api-key (env S2P_ADMIN_API_KEY)")
	root.StringVar(&cfg.ctlToken, "ctl-token", cfg.ctlToken, "Plugin host CLI control token (env S2P_CTL_TOKEN)")
	root.BoolVar(&cfg.asJSON, "json", false, "Output raw JSON response")
	root.Usage = printUsage

	if err := root.Parse(args); err != nil {
		return 2
	}
	rest := root.Args()
	if len(rest) == 0 {
		printUsage()
		return 2
	}

	cfg.hostURL = strings.TrimRight(cfg.hostURL, "/")
	cmd := rest[0]
	cmdArgs := rest[1:]

	var err error
	switch cmd {
	case "health":
		err = cmdHealth(cfg)
	case "list", "ls":
		err = cmdList(cfg)
	case "install":
		err = cmdInstall(cfg, cmdArgs)
	case "enable":
		err = cmdToggle(cfg, "enable", cmdArgs)
	case "disable":
		err = cmdToggle(cfg, "disable", cmdArgs)
	case "uninstall", "rm":
		err = cmdUninstall(cfg, cmdArgs)
	case "help", "-h", "--help":
		printUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		printUsage()
		return 2
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `s2pctl - Sub2API Plugin Host Lifecycle CLI

Usage:
  s2pctl [global flags] <command> [command args]

Global Flags:
  --url <url>          Plugin host URL (default $S2P_HOST_URL or http://127.0.0.1:8088)
  --token <jwt>        Sub2API admin Bearer JWT (env S2P_ADMIN_TOKEN)
  --api-key <key>      Sub2API admin x-api-key (env S2P_ADMIN_API_KEY)
  --ctl-token <tok>    Host CLI control token (env S2P_CTL_TOKEN / PLUGIN_CTL_TOKEN)
  --json               Print raw JSON output

Commands:
  health                           Check plugin-host & PostgreSQL health
  list                             List installed plugins and status
  install [--enable] <path|id>     Install plugin from local dir, .tar.gz, .zip, or host source ID
  enable <id>                      Enable an installed plugin
  disable <id>                     Disable an installed plugin
  uninstall [--purge] <id>         Uninstall a plugin (--purge also deletes saved config)
`)
}

func cmdHealth(cfg cliConfig) error {
	env, err := doRequest(cfg, http.MethodGet, "/api/plugins/health", "", nil)
	if err != nil {
		return err
	}
	if cfg.asJSON {
		printPrettyJSON(env.Data)
		return nil
	}
	var data struct {
		Status         string   `json:"status"`
		Version        string   `json:"version"`
		UptimeSec      int64    `json:"uptime_sec"`
		Database       string   `json:"database"`
		EnabledPlugins []string `json:"enabled_plugins"`
	}
	_ = json.Unmarshal(env.Data, &data)
	fmt.Printf("status:          %s\n", data.Status)
	fmt.Printf("version:         %s\n", data.Version)
	fmt.Printf("uptime:          %ds\n", data.UptimeSec)
	fmt.Printf("database:        %s\n", data.Database)
	fmt.Printf("enabled_plugins: %s\n", strings.Join(data.EnabledPlugins, ", "))
	return nil
}

func cmdList(cfg cliConfig) error {
	env, err := doRequest(cfg, http.MethodGet, "/api/plugins", "", nil)
	if err != nil {
		return err
	}
	if cfg.asJSON {
		printPrettyJSON(env.Data)
		return nil
	}
	var data struct {
		Items []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Version   string `json:"version"`
			Status    string `json:"status"`
			UpdatedAt string `json:"updated_at"`
		} `json:"items"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return err
	}
	if len(data.Items) == 0 {
		fmt.Println("No plugins installed.")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tVERSION\tSTATUS\tNAME\tUPDATED")
	for _, it := range data.Items {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.ID, it.Version, it.Status, it.Name, it.UpdatedAt)
	}
	return tw.Flush()
}

func cmdInstall(cfg cliConfig, args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	enable := fs.Bool("enable", false, "Enable plugin immediately after installation")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: s2pctl install [--enable] <path-to-dir-or-archive-or-id>")
	}
	target := fs.Arg(0)

	info, statErr := os.Stat(target)
	var (
		env *apiEnvelope
		err error
	)

	if statErr == nil {
		// Local path exists: upload via multipart so CLI works both locally and remotely.
		var archiveBytes []byte
		filename := filepath.Base(target)
		if info.IsDir() {
			archiveBytes, err = packDirToTarGz(target)
			if err != nil {
				return fmt.Errorf("pack directory %q: %w", target, err)
			}
			filename = filename + ".tar.gz"
		} else {
			archiveBytes, err = os.ReadFile(target)
			if err != nil {
				return fmt.Errorf("read archive %q: %w", target, err)
			}
		}

		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		if *enable {
			_ = mw.WriteField("enable", "true")
		}
		part, err := mw.CreateFormFile("file", filename)
		if err != nil {
			return err
		}
		if _, err := part.Write(archiveBytes); err != nil {
			return err
		}
		if err := mw.Close(); err != nil {
			return err
		}

		env, err = doRequest(cfg, http.MethodPost, "/api/plugins/install", mw.FormDataContentType(), &body)
	} else {
		// Not a local path: ask plugin-host to install from server-side path or PLUGIN_SOURCE_DIR ID.
		payload, _ := json.Marshal(map[string]any{
			"source_path": target,
			"enable":      *enable,
		})
		env, err = doRequest(cfg, http.MethodPost, "/api/plugins/install", "application/json", bytes.NewReader(payload))
	}
	if err != nil {
		return err
	}

	if cfg.asJSON {
		printPrettyJSON(env.Data)
		return nil
	}
	var rec struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		Status  string `json:"status"`
	}
	_ = json.Unmarshal(env.Data, &rec)
	fmt.Printf("Installed plugin %s (version=%s, status=%s)\n", rec.ID, rec.Version, rec.Status)
	return nil
}

func cmdToggle(cfg cliConfig, action string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: s2pctl %s <plugin-id>", action)
	}
	id := url.PathEscape(args[0])
	env, err := doRequest(cfg, http.MethodPost, fmt.Sprintf("/api/plugins/%s/%s", id, action), "", nil)
	if err != nil {
		return err
	}
	if cfg.asJSON {
		printPrettyJSON(env.Data)
		return nil
	}
	var rec struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(env.Data, &rec)
	fmt.Printf("Plugin %s is now %s\n", rec.ID, rec.Status)
	return nil
}

func cmdUninstall(cfg cliConfig, args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	purge := fs.Bool("purge", false, "Also remove persisted plugin configuration")
	// Support both `uninstall --purge id` and `uninstall id --purge`
	reordered := reorderFlagsFirst(args, map[string]bool{"--purge": false, "-purge": false})
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: s2pctl uninstall <plugin-id> [--purge]")
	}
	id := url.PathEscape(fs.Arg(0))
	endpoint := fmt.Sprintf("/api/plugins/%s", id)
	if *purge {
		endpoint += "?purge=true"
	}
	env, err := doRequest(cfg, http.MethodDelete, endpoint, "", nil)
	if err != nil {
		return err
	}
	if cfg.asJSON {
		printPrettyJSON(env.Data)
		return nil
	}
	fmt.Printf("Uninstalled plugin %s (purged=%t)\n", fs.Arg(0), *purge)
	return nil
}

func reorderFlagsFirst(args []string, takesVal map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if takesVal[a] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}

func doRequest(cfg cliConfig, method, endpoint, contentType string, body io.Reader) (*apiEnvelope, error) {
	req, err := http.NewRequest(method, cfg.hostURL+endpoint, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	if cfg.ctlToken != "" {
		req.Header.Set("X-Plugin-Ctl-Token", cfg.ctlToken)
	} else if cfg.token != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.token)
	} else if cfg.apiKey != "" {
		req.Header.Set("x-api-key", cfg.apiKey)
	}

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if resp.StatusCode >= 400 || env.Code != 0 {
		if env.Reason != "" {
			return nil, fmt.Errorf("[%s] %s (HTTP %d)", env.Reason, env.Message, resp.StatusCode)
		}
		return nil, fmt.Errorf("%s (HTTP %d)", env.Message, resp.StatusCode)
	}
	return &env, nil
}

func packDirToTarGz(dir string) ([]byte, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	err = filepath.WalkDir(absDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(absDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func printPrettyJSON(raw json.RawMessage) {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		fmt.Println(string(raw))
		return
	}
	fmt.Println(buf.String())
}

func envOrDefault(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
