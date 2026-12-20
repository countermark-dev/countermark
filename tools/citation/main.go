// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Command citation keeps the citation files in step with a release. The
// release runbook runs it before tagging:
//
//	go run ./tools/citation -version 0.3.0 -date 2027-01-05
//
// It sets the version and date in CITATION.cff and codemeta.json, and
// writes the "Cite Countermark" block in README.md from CITATION.cff. With
// -check it changes nothing and fails if any of them is out of step.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

func main() {
	root := flag.String("root", ".", "the repository")
	version := flag.String("version", "", "the release, like 0.3.0")
	date := flag.String("date", "", "its date, like 2027-01-05")
	check := flag.Bool("check", false, "change nothing; fail if a file is out of step")
	flag.Parse()
	var err error
	if *check {
		err = Check(*root)
	} else {
		err = Update(*root, *version, *date)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "citation:", err)
		os.Exit(1)
	}
}

var (
	cffVersion = regexp.MustCompile(`(?m)^version: .*$`)
	cffDate    = regexp.MustCompile(`(?m)^date-released: .*$`)
	metaVer    = regexp.MustCompile(`"version": "[^"]*"`)
	metaDate   = regexp.MustCompile(`"dateModified": "[^"]*"`)
	semver     = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	isoDate    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	released   = regexp.MustCompile(`(?m)^## \[(\d+\.\d+\.\d+)\] - (\d{4}-\d{2}-\d{2})$`)
)

const (
	blockStart = "<!-- cite:start (written by tools/citation from CITATION.cff) -->"
	blockEnd   = "<!-- cite:end -->"
)

// Update sets the release in every file.
func Update(root, version, date string) error {
	if !semver.MatchString(version) || !isoDate.MatchString(date) {
		return errors.New("give -version like 0.3.0 and -date like 2027-01-05")
	}
	cff, err := os.ReadFile(filepath.Join(root, "CITATION.cff"))
	if err != nil {
		return err
	}
	c := cffVersion.ReplaceAllString(string(cff), "version: "+version)
	c = cffDate.ReplaceAllString(c, `date-released: "`+date+`"`)
	meta, err := os.ReadFile(filepath.Join(root, "codemeta.json"))
	if err != nil {
		return err
	}
	m := metaVer.ReplaceAllString(string(meta), `"version": "`+version+`"`)
	m = metaDate.ReplaceAllString(m, `"dateModified": "`+date+`"`)
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		return err
	}
	r, err := withBlock(string(readme), Block(version, date))
	if err != nil {
		return err
	}
	for name, body := range map[string]string{"CITATION.cff": c, "codemeta.json": m, "README.md": r} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil { // #nosec G306 -- files in the repository
			return err
		}
	}
	return nil
}

// Check fails when the files don't name the newest release in CHANGELOG.md.
func Check(root string) error {
	log, err := os.ReadFile(filepath.Join(root, "CHANGELOG.md"))
	if err != nil {
		return err
	}
	last := released.FindStringSubmatch(string(log))
	if last == nil {
		return errors.New("CHANGELOG.md names no release")
	}
	version, date := last[1], last[2]
	cff, err := os.ReadFile(filepath.Join(root, "CITATION.cff"))
	if err != nil {
		return err
	}
	meta, err := os.ReadFile(filepath.Join(root, "codemeta.json"))
	if err != nil {
		return err
	}
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		return err
	}
	var problems []string
	if cffVersion.FindString(string(cff)) != "version: "+version || cffDate.FindString(string(cff)) != `date-released: "`+date+`"` {
		problems = append(problems, "CITATION.cff")
	}
	if metaVer.FindString(string(meta)) != `"version": "`+version+`"` || metaDate.FindString(string(meta)) != `"dateModified": "`+date+`"` {
		problems = append(problems, "codemeta.json")
	}
	if want, err := withBlock(string(readme), Block(version, date)); err != nil || want != string(readme) {
		problems = append(problems, "README.md")
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s don't name %s of %s, the newest release in CHANGELOG.md; run: go run ./tools/citation -version %s -date %s",
			strings.Join(problems, ", "), version, date, version, date)
	}
	return nil
}

// Block is the README's citation section for a release.
func Block(version, date string) string {
	year := date[:4]
	return blockStart + "\n" +
		"APA:\n\n" +
		"> Izuafa, A. (" + year + "). *Countermark* (Version " + version + ") [Computer software]. Izusoft Technologies. https://github.com/countermark-dev/countermark\n\n" +
		"BibTeX:\n\n" +
		"```bibtex\n" +
		"@software{izuafa_countermark_" + year + ",\n" +
		"  author    = {Izuafa, Abdulrafiu},\n" +
		"  title     = {Countermark},\n" +
		"  version   = {" + version + "},\n" +
		"  year      = {" + year + "},\n" +
		"  publisher = {Izusoft Technologies},\n" +
		"  url       = {https://github.com/countermark-dev/countermark},\n" +
		"  license   = {Apache-2.0}\n" +
		"}\n" +
		"```\n" +
		blockEnd
}

func withBlock(readme, block string) (string, error) {
	i, j := strings.Index(readme, blockStart), strings.Index(readme, blockEnd)
	if i < 0 || j < i {
		return "", errors.New("README.md has no cite block")
	}
	return readme[:i] + block + readme[j+len(blockEnd):], nil
}
