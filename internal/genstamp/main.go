// Command genstamp computes deterministic SHA-256 build-time identity stamps for
// every in-process Go producer package and its transitive non-stdlib imports,
// writing stamps_gen.go so shipped binaries know each producer's hash without
// source files on disk (Standard B2).
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const modulePath = "github.com/lythka/hao"

type goPkg struct {
	ImportPath string   `json:"ImportPath"`
	Dir        string   `json:"Dir"`
	Standard   bool     `json:"Standard"`
	GoFiles    []string `json:"GoFiles"`
	CgoFiles   []string `json:"CgoFiles"`
	EmbedFiles []string `json:"EmbedFiles"`
	Imports    []string `json:"Imports"`
	Deps       []string `json:"Deps"`
	Module     *struct {
		Path    string `json:"Path"`
		Version string `json:"Version"`
	} `json:"Module"`
}

// discoverProducerPackages auto-discovers every Go package under producers/
// so newly added producer packages automatically inherit build-time stamping.
func discoverProducerPackages(root string) ([]string, error) {
	cmd := exec.Command("go", "list", "./producers/...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("go list ./producers/...: %w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, fmt.Errorf("go list ./producers/...: %w", err)
	}
	prefix := modulePath + "/"
	var pkgs []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, prefix) {
			return nil, fmt.Errorf("unexpected producer package %q outside %s", line, modulePath)
		}
		pkgs = append(pkgs, strings.TrimPrefix(line, prefix))
	}
	slices.Sort(pkgs)
	pkgs = slices.Compact(pkgs)
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("no producer packages discovered under %s/producers", root)
	}
	return pkgs, nil
}

func main() {
	outPath := flag.String("out", "stamps_gen.go", "output Go file path")
	pkgName := flag.String("pkg", "register", "Go package name for generated file")
	rootFlag := flag.String("root", "", "repo root (auto-detected via go.mod if empty)")
	flag.Parse()

	root := *rootFlag
	if root == "" {
		var err error
		root, err = findRepoRoot()
		if err != nil {
			fmt.Fprintf(os.Stderr, "genstamp: %v\n", err)
			os.Exit(1)
		}
	}

	producerPackages, err := discoverProducerPackages(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "genstamp: %v\n", err)
		os.Exit(1)
	}

	stamps, err := computeStamps(root, producerPackages)
	if err != nil {
		fmt.Fprintf(os.Stderr, "genstamp: %v\n", err)
		os.Exit(1)
	}

	src, err := render(*pkgName, producerPackages, stamps)
	if err != nil {
		fmt.Fprintf(os.Stderr, "genstamp: render: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, src, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "genstamp: write %s: %v\n", *outPath, err)
		os.Exit(1)
	}
}

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.work not found above %s", dir)
		}
		dir = parent
	}
}

func computeStamps(root string, pkgs []string) (map[string]string, error) {
	// Resolve all repo packages and their transitive deps in one go list invocation.
	args := []string{"list", "-deps", "-json"}
	for _, p := range pkgs {
		args = append(args, "./"+p)
	}
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("go list: %w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, fmt.Errorf("go list: %w", err)
	}
	byImport := map[string]*goPkg{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p goPkg
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode go list: %w", err)
		}
		cp := p
		byImport[p.ImportPath] = &cp
	}

	// Pre-hash each individual non-stdlib package deterministically.
	pkgHash := map[string]string{}
	hashOne := func(ip string) (string, error) {
		if h, ok := pkgHash[ip]; ok {
			return h, nil
		}
		p, ok := byImport[ip]
		if !ok {
			return "", fmt.Errorf("missing package metadata for %s", ip)
		}
		h := sha256.New()
		fmt.Fprintf(h, "pkg %s\n", ip)
		if strings.HasPrefix(ip, modulePath+"/") {
			files := make([]string, 0, len(p.GoFiles)+len(p.CgoFiles)+len(p.EmbedFiles))
			files = append(files, p.GoFiles...)
			files = append(files, p.CgoFiles...)
			files = append(files, p.EmbedFiles...)
			slices.Sort(files)
			files = slices.Compact(files)
			for _, f := range files {
				data, err := os.ReadFile(filepath.Join(p.Dir, f))
				if err != nil {
					return "", fmt.Errorf("read %s/%s: %w", ip, f, err)
				}
				fsum := sha256.Sum256(data)
				fmt.Fprintf(h, "file %s %d %x\n", filepath.ToSlash(f), len(data), fsum)
			}
		} else if p.Module != nil {
			// Third-party dependency: key on pinned module path + version.
			fmt.Fprintf(h, "mod %s@%s\n", p.Module.Path, p.Module.Version)
		}
		sum := hex.EncodeToString(h.Sum(nil))
		pkgHash[ip] = sum
		return sum, nil
	}

	stamps := make(map[string]string, len(pkgs))
	for _, rel := range pkgs {
		ip := modulePath + "/" + rel
		p, ok := byImport[ip]
		if !ok {
			return nil, fmt.Errorf("producer package %s not found in go list output", ip)
		}
		closure := []string{ip}
		for _, dep := range p.Deps {
			dp, ok := byImport[dep]
			if !ok || dp.Standard {
				continue
			}
			closure = append(closure, dep)
		}
		slices.Sort(closure)
		closure = slices.Compact(closure)

		h := sha256.New()
		fmt.Fprintf(h, "producer-stamp-v1 %s\n", rel)
		for _, dep := range closure {
			ph, err := hashOne(dep)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(h, "%s %s\n", dep, ph)
		}
		stamps[rel] = hex.EncodeToString(h.Sum(nil))
	}
	return stamps, nil
}

func render(pkgName string, pkgs []string, stamps map[string]string) ([]byte, error) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "// Code generated by internal/genstamp; DO NOT EDIT.\n\n")
	fmt.Fprintf(&b, "package %s\n\n", pkgName)
	fmt.Fprintf(&b, "// producerStamps maps each in-process producer package path to the SHA-256\n")
	fmt.Fprintf(&b, "// of its non-test source files, embedded assets, and transitive non-stdlib imports.\n")
	fmt.Fprintf(&b, "var producerStamps = map[string]string{\n")
	sorted := append([]string(nil), pkgs...)
	slices.Sort(sorted)
	for _, p := range sorted {
		fmt.Fprintf(&b, "\t%q: %q,\n", p, stamps[p])
	}
	fmt.Fprintf(&b, "}\n")
	return format.Source(b.Bytes())
}
