// Package monitor watches a MUST inverter over USB and serves a web dashboard, Telegram notifications
// and Prometheus metrics. It only ever reads from the inverter.
package monitor

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

var version = "dev" // set by Main

// defaultDataDir: systemd's StateDirectory, else the user's state directory.
func defaultDataDir() string {
	if d := os.Getenv("STATE_DIRECTORY"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "must-monitor")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "must-monitor")
}

// Main runs the program: reads the command line and works until it is told to stop.
func Main(v string) {
	version = v
	port := flag.String("port", "", "serial port, e.g. /dev/ttyUSB0 (default: find the USB adapter)")
	listen := flag.String("listen", ":8080", "address of the web dashboard; 127.0.0.1:8080 = this computer only")
	data := flag.String("data", defaultDataDir(), "directory for settings and history")
	backupDir := flag.String("backup-dir", "", "directory for hourly backups (default: DATA/backup)")
	keepDays := flag.Int("keep-days", defaultKeepDays, "how many days of history to keep, 1-90")
	hosts := flag.String("host", "", "domain name(s) the dashboard is opened by, comma-separated; IP addresses and local names always work")
	demo := flag.Bool("demo", false, "simulate an inverter; uses a temporary data directory")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	if flag.NArg() > 0 {
		log.Fatalf("unexpected argument: %s", flag.Arg(0))
	}
	if *keepDays < 1 || *keepDays > maxKeepDays {
		log.Fatalf("-keep-days must be 1..%d", maxKeepDays)
	}
	if os.Getenv("JOURNAL_STREAM") != "" {
		log.SetFlags(0) // journald adds its own timestamps
	}

	open := serialOpener(*port)
	if *demo {
		tmp, err := os.MkdirTemp("", "must-monitor-demo-")
		if err != nil {
			log.Fatal(err)
		}
		defer os.RemoveAll(tmp)
		*data, *backupDir, open = tmp, "", demoOpener()
	}
	if *backupDir == "" {
		*backupDir = filepath.Join(*data, "backup")
	}
	app, err := newApp(*data, *backupDir, *keepDays, open)
	if err != nil {
		log.Fatal(err)
	}
	for h := range strings.SplitSeq(strings.ToLower(*hosts), ",") {
		if h = strings.TrimSpace(h); h != "" {
			app.hosts = append(app.hosts, h)
		}
	}
	if *demo {
		seedDemo(app)
	}
	log.Printf("must-monitor %s, data in %s", version, *data)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app.run(ctx, *listen)
}
