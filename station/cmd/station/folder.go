package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/Spanwire/station/station/internal/config"
)

// folderCmd adds, removes and lists the station's folders (roots), on this machine only (ADR 0025): the running
// station picks a change up without a restart. It never prompts, so an agent can run it: exit 0 on success, also
// when a folder is covered already; otherwise an error on one line.
func folderCmd(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("folder needs add, remove or list")
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("folder "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	_, cfgPath, resolve := instanceFlags(fs, "the configuration file")
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return fmt.Errorf("folder %s: %w", sub, err)
	}
	if err := resolve(); err != nil {
		return err
	}
	switch sub {
	case "add":
		return folderAdd(*cfgPath, pos, out)
	case "remove":
		return folderRemove(*cfgPath, pos, out)
	case "list":
		return folderList(*cfgPath, pos, out)
	}
	return fmt.Errorf("folder %s: use add, remove or list", sub)
}

// folderAdd adds the folder pos names, or the current one, to the station's folders.
func folderAdd(cfgPath string, pos []string, out io.Writer) error {
	if len(pos) > 1 {
		return errors.New("folder add takes one folder")
	}
	folder := "."
	if len(pos) == 1 {
		folder = expandHome(pos[0])
	}
	dir, covered, _, err := config.AddRoot(cfgPath, home(), folder)
	if err != nil {
		return err
	}
	if covered != "" {
		fmt.Fprintf(out, "%s is in %s, one of this station's folders already; nothing changed\n", dir, covered)
		return nil
	}
	fmt.Fprintf(out, "added %s: sessions may start there now\n", dir)
	return nil
}

// folderRemove takes the folder pos names out of the station's folders.
func folderRemove(cfgPath string, pos []string, out io.Writer) error {
	if len(pos) != 1 {
		return errors.New("folder remove takes the folder to remove")
	}
	if _, err := config.RemoveRoot(cfgPath, home(), expandHome(pos[0])); err != nil {
		return err
	}
	fmt.Fprintf(out, "removed %s: new sessions can't start there; running ones go on\n", pos[0])
	return nil
}

// folderList prints the station's folders, one absolute path per line.
func folderList(cfgPath string, pos []string, out io.Writer) error {
	if len(pos) != 0 {
		return errors.New("folder list takes no folder")
	}
	cfg, err := config.Load(cfgPath, home())
	if err != nil {
		return err
	}
	for _, r := range cfg.Roots {
		fmt.Fprintln(out, r)
	}
	return nil
}

// parseInterleaved parses fs's flags before and after the positional arguments, which it returns.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// listCmd prints the stations installed on this machine, never their tokens: with --json, as an array.
func listCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print a JSON array")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("list: %w", err)
	}
	if fs.NArg() != 0 {
		return errors.New("list takes no arguments")
	}
	stations, err := config.ListInstalled(root(), home())
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return enc.Encode(stations)
	}
	for _, s := range stations {
		name := s.Name
		if name == "" {
			name = "(default)"
		}
		if s.Error != "" {
			fmt.Fprintf(out, "%s\t%s\t%s\n", name, s.Config, s.Error)
			continue
		}
		fmt.Fprintf(out, "%s\t%s\t%s\n", name, s.Boundary, s.URL)
	}
	return nil
}
