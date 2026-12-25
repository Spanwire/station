package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"

	"github.com/Spanwire/station/station/internal/config"
)

// folderCmd adds, removes and lists the station's folders (roots), on this machine only (ADR 0025). It never
// prompts on stdin: exit 0 on success, also when a folder is covered already; otherwise an error on one line. add
// asks the person (Touch ID, or the terminal) and keeps the folder among the approved ones, which the running station
// uses at once; a folder only written into the configuration waits for that approval.
func folderCmd(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("folder needs add, remove or list")
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("folder "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name, cfgPath, resolve := instanceFlags(fs, "the configuration file")
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return fmt.Errorf("folder %s: %w", sub, err)
	}
	if err := resolve(); err != nil {
		return err
	}
	st := folderStation{name: *name, path: *cfgPath}
	m, path, err := readManaged(*name)
	if err != nil {
		return fmt.Errorf("no folder is used: the administrator's file can't be used: %w", err)
	}
	if m.Folders != nil {
		if sub == "list" && len(pos) == 0 {
			for _, f := range m.Folders {
				fmt.Fprintln(out, f)
			}
			return nil
		}
		return fmt.Errorf("folder %s: the administrator sets this station's folders in %s: change them there, then restart the station", sub, path)
	}
	switch sub {
	case "add":
		return st.add(pos, out)
	case "remove":
		return st.remove(pos, out)
	case "list":
		return st.list(pos, out)
	}
	return fmt.Errorf("folder %s: use add, remove or list", sub)
}

// folderStation is the station a folder command changes: its instance name and configuration file.
type folderStation struct{ name, path string }

// dataDir is where the station keeps its approved folders.
func (s folderStation) dataDir() (string, error) {
	cfg, err := loadInstance(s.path, s.name)
	if err != nil {
		return "", err
	}
	return cfg.DataDir, nil
}

// add adds the folder pos names, or the current one, to the station's folders, once the person confirmed it.
func (s folderStation) add(pos []string, out io.Writer) error {
	if len(pos) > 1 {
		return errors.New("folder add takes one folder")
	}
	folder := "."
	if len(pos) == 1 {
		folder = expandHome(pos[0])
	}
	dir, err := config.ResolveFolder(folder)
	if err != nil {
		return err
	}
	if err := config.CheckAddable(dir); err != nil {
		return err
	}
	data, err := s.dataDir()
	if err != nil {
		return err
	}
	cfg, err := config.Load(s.path, home())
	if err != nil {
		return err
	}
	approved, _, err := config.ReadApproved(data) // none yet: nothing is approved
	if err != nil {
		return err
	}
	if c := config.CoveredBy(dir, cfg.Roots); c != "" && config.CoveredBy(dir, approved) != "" {
		fmt.Fprintf(out, "%s is in %s, one of this station's folders already; nothing changed\n", dir, c)
		return nil
	}
	if inSession() {
		return errInSession
	}
	if err := confirmFolder(s.name, dir); err != nil {
		return err
	}
	// approved first: the running station then takes it at once
	if config.CoveredBy(dir, approved) == "" {
		approved = append(approved, dir)
	}
	if err := config.WriteApproved(data, approved); err != nil {
		return err
	}
	if _, _, _, err := config.AddRoot(s.path, home(), dir); err != nil {
		return err
	}
	fmt.Fprintf(out, "added %s: sessions may start there now\n", dir)
	return nil
}

// remove takes the folder pos names out of whichever holds it: the station's folders, the approved ones, or both.
func (s folderStation) remove(pos []string, out io.Writer) error {
	if len(pos) != 1 {
		return errors.New("folder remove takes the folder to remove")
	}
	data, err := s.dataDir()
	if err != nil {
		return err
	}
	if err := config.RemoveFolder(s.path, home(), data, expandHome(pos[0])); err != nil {
		return err
	}
	fmt.Fprintf(out, "removed %s: new sessions can't start there; running ones go on\n", pos[0])
	return nil
}

// list prints the station's folders in use, one absolute path per line; then, marked, the roots of the
// configuration that wait for approval and the approved folders the configuration doesn't name.
func (s folderStation) list(pos []string, out io.Writer) error {
	if len(pos) != 0 {
		return errors.New("folder list takes no folder")
	}
	data, err := s.dataDir()
	if err != nil {
		return err
	}
	cfg, err := config.Load(s.path, home())
	if err != nil {
		return err
	}
	approved, _, err := config.ReadApproved(data)
	if err != nil {
		return err
	}
	hold, waiting := config.SplitApproved(cfg.Roots, approved)
	for _, r := range hold {
		fmt.Fprintln(out, r)
	}
	for _, r := range waiting {
		fmt.Fprintf(out, "%s  (in the config, not approved: not used)\n", r)
	}
	for _, a := range approved {
		if !slices.Contains(cfg.Roots, a) {
			fmt.Fprintf(out, "%s  (approved, not in the config)\n", a)
		}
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
	for i, s := range stations {
		if m, _, err := readManaged(s.Name); err != nil {
			stations[i].Roots = []string{}
		} else if m.Folders != nil {
			stations[i].Roots = m.Folders
		}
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
