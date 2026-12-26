package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/library"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/logger"
)

// admin left-out names each reason with its files, and puts one reason's back;
// Organise says so and has nothing to open when nothing else is planned.
func TestAdminLeftOut(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := testConfig(t)
	newApp := func() *app { return &app{Session: library.New(cfg, logger.NewNoopLogger(), nil)} }
	run := func(args ...string) (string, error) {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = w
		cmd := newApp().newAdminLeftOutCmd() // one app per command, as each is its own process
		cmd.SetArgs(args)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		runErr := cmd.Execute()
		os.Stdout = stdout
		w.Close()
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(out), `\`, "/"), runErr // Windows
	}

	a := newApp()
	a.Deps = installtest.Location(t)
	if err := a.Open(ctx); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"a.jpg", "b.jpg"} {
		id := int64(i + 1)
		dbtest.SeedFile(t, a.DB(), id, "/src", name, 1)
		dbtest.SeedHash(t, a.DB(), id, name)
		dbtest.SeedEntry(t, a.DB(), id, "/src/"+name, "2024/06_June/03/"+name)
	}
	if _, err := a.LeaveOut(ctx, a.OutputDir(), []string{"md5-of-a.jpg"}, "Blurry"); err != nil {
		t.Fatal(err)
	}
	screen, err := a.newReviewScreen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if view := screen.View(); !strings.Contains(view, "1 file · 1 left out") {
		t.Errorf("Organise doesn't say what is left out:\n%s", view)
	}
	if _, err := a.LeaveOut(ctx, a.OutputDir(), []string{"md5-of-b.jpg"}, "Doubles"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.newReviewScreen(ctx); !errors.Is(err, vfs.ErrNothingNew) {
		t.Errorf("Organise with everything left out = %v, want ErrNothingNew", err)
	}
	a.Shutdown()

	out, err := run()
	if err != nil || out != "Blurry: 1 file\n    /src/a.jpg\nDoubles: 1 file\n    /src/b.jpg\n" {
		t.Errorf("left-out = %q, %v", out, err)
	}
	if _, err := run("--put-back", "blur"); ExitCode(err) != exitUsage {
		t.Errorf("an unknown reason = %v, want exit %d", err, exitUsage)
	}
	if _, err := run("--put-back", "Blurry"); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil || out != "Doubles: 1 file\n    /src/b.jpg\n" {
		t.Errorf("left-out after the put-back = %q, %v; want Doubles alone", out, err)
	}

	// made after, a rule copying its folder as is brings it all the same
	a = newApp()
	a.Deps = installtest.Location(t)
	if err := a.Open(ctx); err != nil {
		t.Fatal(err)
	}
	asIs := func(c *config.Settings) error {
		c.FolderRules = append(c.FolderRules, config.FolderRule{Source: "/src", SendTo: "src"})
		return nil
	}
	if err := a.UpdateSettings(ctx, a.OutputDir(), asIs, false); err != nil {
		t.Fatal(err)
	}
	a.Shutdown()
	if out, err := run(); err != nil || out != "Doubles: 0 files\n    /src/b.jpg (not left out: its folder is copied as is)\n" {
		t.Errorf("left-out with the folder copied as is = %q, %v", out, err)
	}
}
