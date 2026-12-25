package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/jammutkarsh/wandersort/pkg/core/library"
	"github.com/jammutkarsh/wandersort/pkg/human"
	"github.com/jammutkarsh/wandersort/pkg/location"
	wspath "github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/tui"
)

const flagPutBack = "put-back"

func (a *app) newAdminLeftOutCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "left-out",
		Short: "List the files left out of the library, or put them back",
		Long: `A program using this library can leave files out of it by what they contain:
no copy of them is planned, wherever it is found, until they are put back. A
RAW, its JPG and an edited version of one shot go and come back together.
Lists them under the reason each was left out for. Files already copied into
the library are not touched, and a folder copied as is is copied whole: a file
in one is marked, and not counted.

--put-back takes that reason and puts its files back in the plan.`,
		Example: `# See what is left out, and why
wandersort admin left-out

# Put back everything left out as "Blurry"
wandersort admin left-out --put-back Blurry`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runLeftOut(cmd)
		},
	}
	cmd.Flags().String(flagPutBack, "", "Put back the files left out for this reason")
	cmd.Flags().Bool(flagYes, false, "Skip the confirmation prompt")
	return cmd
}

func (a *app) runLeftOut(cmd *cobra.Command) error {
	if !a.LibraryExists() {
		return a.noLibrary()
	}
	ctx, cancel := interruptible()
	defer cancel()
	if err := a.Open(ctx); err != nil {
		return err
	}
	defer a.closeDBs()
	dir, files, err := a.LeftOut(ctx)
	if err != nil {
		return err
	}

	if !cmd.Flags().Changed(flagPutBack) {
		printLeftOut(files)
		return nil
	}
	reason, _ := cmd.Flags().GetString(flagPutBack)
	var contents []string
	for _, f := range files {
		if f.Label == reason {
			contents = append(contents, f.Content)
		}
	}
	if len(contents) == 0 {
		return withCode(exitUsage, fmt.Errorf("nothing is left out as %q; 'wandersort admin left-out' lists the reasons", reason))
	}
	places := func(ctx context.Context) (*location.Resolver, error) {
		a.Deps = a.newDeps(nil, nil)
		a.Deps.Start(ctx)
		return a.Deps.Location(ctx)
	}
	yes, _ := cmd.Flags().GetBool(flagYes)
	err = a.PutBack(ctx, dir, contents, places, yes)
	if errors.Is(err, library.ErrDiscardsEdits) {
		if !a.confirm(cmd, "Sort the files not copied yet again? Your edits in Organise are discarded.",
			"The plan was made without these files, so it is made again.") {
			return fmt.Errorf("nothing was put back")
		}
		err = a.PutBack(ctx, dir, contents, places, true)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, tui.OK.Render("Put back "+human.Plural(len(contents), "file", "files")+"."))
	return nil
}

// printLeftOut lists files under the reason each was left out for.
func printLeftOut(files []library.LeftOutFile) {
	if len(files) == 0 {
		fmt.Fprintln(os.Stderr, "Nothing is left out.")
		return
	}
	byReason, out := map[string][]string{}, map[string]int{}
	var reasons []string
	paths := wspath.New()
	for _, f := range files {
		if !slices.Contains(reasons, f.Label) {
			reasons = append(reasons, f.Label)
		}
		name := "(no longer found: " + f.Content + ")"
		if f.Path != "" {
			name = paths.RelativeToHome(f.Path)
		}
		if f.AsIs {
			name += " (not left out: its folder is copied as is)"
		} else {
			out[f.Label]++
		}
		byReason[f.Label] = append(byReason[f.Label], name)
	}
	for _, reason := range reasons {
		fmt.Printf("%s: %s\n", reason, human.Plural(out[reason], "file", "files"))
		for _, name := range byReason[reason] {
			fmt.Printf("    %s\n", name)
		}
	}
}
