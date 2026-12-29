package main

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// diskUser looks for a VM on this host, other than the given one, that uses one
// of the files. It returns the VM and the file, or "". A VM uses its disks and
// media, and the images on which these are based. The definition of a VM that
// is off does not name the latter.
func diskUser(except string, paths ...string) (vm, path string, err error) {
	files := make([]os.FileInfo, len(paths))
	for i, path := range paths {
		if files[i], err = os.Stat(path); err != nil {
			return "", "", err
		}
	}
	listed, err := localVirsh("list", "--all", "--name")
	if err != nil {
		return "", "", fmt.Errorf("cannot list the VMs: %w", err)
	}
	for _, vm := range virshNames(listed) {
		if vm == except {
			continue
		}
		used, err := usedFiles(vm)
		if err != nil {
			return "", "", fmt.Errorf("cannot read the definition of %s: %w", vm, err)
		}
		for _, name := range used {
			other, err := os.Stat(name)
			if err != nil {
				continue // the VM cannot use it either
			}
			if i := slices.IndexFunc(files, func(f os.FileInfo) bool { return os.SameFile(f, other) }); i >= 0 {
				return vm, paths[i], nil
			}
		}
	}
	return "", "", nil
}

func usedFiles(vm string) ([]string, error) {
	definition, err := localVirsh("dumpxml", vm)
	if err != nil {
		return nil, err
	}
	files, err := definedFiles(definition)
	if err != nil {
		return nil, err
	}
	// A running VM has an id, and can have other disks after its next start.
	if start, _, _ := strings.Cut(definition, ">"); strings.Contains(start, " id=") {
		if definition, err = localVirsh("dumpxml", "--inactive", vm); err != nil {
			return nil, err
		}
		next, err := definedFiles(definition)
		if err != nil {
			return nil, err
		}
		files = append(files, next...)
	}
	return withBaseImages(files), nil
}

type imageFile struct{ path, format string }

// definedFiles returns the files that the disks of a definition name.
func definedFiles(definition string) ([]imageFile, error) {
	var files []imageFile
	format := ""
	for d := xml.NewDecoder(strings.NewReader(definition)); ; {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		element, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		attr := map[string]string{}
		for _, a := range element.Attr {
			attr[a.Name.Local] = a.Value
		}
		switch element.Name.Local {
		case "disk", "backingStore":
			format = ""
		case "driver", "format":
			format = attr["type"]
		case "source":
			if attr["file"] != "" {
				files = append(files, imageFile{attr["file"], format})
			} else if attr["pool"] != "" && attr["volume"] != "" {
				path, err := localVirsh("vol-path", "--pool", attr["pool"], attr["volume"])
				if err == nil {
					files = append(files, imageFile{path, format})
				}
			}
		}
	}
	if nvram, err := nvramFile(definition); err == nil && nvram != "" {
		files = append(files, imageFile{nvram, "raw"})
	}
	return files, nil
}

// withBaseImages adds the files that the images name. What cannot be read is
// left out: no VM can use it either. The guest writes what a raw image
// contains, so nothing in it is taken for a name.
func withBaseImages(images []imageFile) (paths []string) {
	for ; len(images) > 0; images = images[1:] {
		image := images[0]
		if slices.Contains(paths, image.path) {
			continue
		}
		paths = append(paths, image.path)
		if image.format == "" || image.format == "raw" {
			continue
		}
		// -U: the image may be in use.
		out, err := exec.Command("qemu-img", "info", "-U", "-f", image.format, "--output=json", image.path).Output()
		var info struct {
			Base       string `json:"full-backing-filename"`
			BaseFormat string `json:"backing-filename-format"`
			Specific   struct {
				Data struct {
					File string `json:"data-file"`
				} `json:"data"`
			} `json:"format-specific"`
		}
		if err != nil || json.Unmarshal(out, &info) != nil {
			continue
		}
		if info.Base != "" {
			images = append(images, imageFile{info.Base, info.BaseFormat})
		}
		if file := info.Specific.Data.File; file != "" {
			if !filepath.IsAbs(file) {
				file = filepath.Join(filepath.Dir(image.path), file)
			}
			images = append(images, imageFile{file, "raw"})
		}
	}
	return paths
}
