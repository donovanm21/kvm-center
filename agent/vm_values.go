package main

// Checks for values from the API that end up in a VM's definition or on a
// virt-install command line. A VM can use whatever its definition names, as
// root, so its disks and media have to come from a storage pool.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// plainName matches device, model, bridge and OS names: no quotes, commas,
// spaces or leading dash.
var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

func checkPlainName(field, value string) error {
	if !plainName.MatchString(value) {
		return fmt.Errorf("invalid %s %q", field, value)
	}
	return nil
}

// checkPoolDir allows a directory that is, or lies in, a storage pool.
func checkPoolDir(path string, roots []string) error {
	if err := checkPathForm(path); err != nil {
		return err
	}
	if !pathWithinAllowedRoots(path, roots) {
		return fmt.Errorf("%s is not in a storage pool", path)
	}
	return nil
}

// checkPoolFile allows a file in a storage pool, or a block device that libvirt
// lists as a volume of a pool, such as an LVM volume.
func checkPoolFile(path string, roots []string) error {
	if err := checkPathForm(path); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("cannot use %s: %w", path, err)
	}
	switch {
	case info.Mode().IsRegular() && pathWithinAllowedRoots(path, roots):
		return nil
	case info.Mode()&os.ModeDevice != 0 && info.Mode()&os.ModeCharDevice == 0 &&
		exec.Command("virsh", "vol-pool", path).Run() == nil:
		return nil
	}
	return fmt.Errorf("%s is not a file in a storage pool", path)
}

// A comma separates options in virt-install arguments.
func checkPathForm(path string) error {
	if !filepath.IsAbs(path) || strings.Contains(path, ",") {
		return fmt.Errorf("%q is not an absolute path without commas", path)
	}
	return nil
}

// checkPoolImage is checkPoolFile for a disk image. Image formats can name
// further files, which the VM would then use too: backing files, external data
// files and extents. They have to be in a storage pool as well.
func checkPoolImage(path string, roots []string) error {
	pending, seen := []string{path}, map[string]bool{}
	for len(pending) > 0 {
		image := pending[0]
		pending = pending[1:]
		if seen[image] {
			continue
		}
		if seen[image] = true; len(seen) > 64 {
			return errors.New("the disk image refers to too many files")
		}
		if err := checkPoolFile(image, roots); err != nil {
			if image != path {
				return fmt.Errorf("the disk image refers to another file: %w", err)
			}
			return err
		}
		// -U: the image may be in use as the backing file of a running VM.
		out, err := exec.Command("qemu-img", "info", "-U", "--output=json", image).Output()
		if err != nil {
			return fmt.Errorf("cannot read disk image %s: %w", image, err)
		}
		var info any
		if err := json.Unmarshal(out, &info); err != nil {
			return fmt.Errorf("cannot read disk image %s: %w", image, err)
		}
		pending = append(pending, imageReferences(info, filepath.Dir(image))...)
	}
	return nil
}

// imageReferences collects every file named anywhere in qemu-img's output. A
// name that is not a path, such as nbd://host or json:{…}, stays as it is, so
// checkPoolFile refuses it.
func imageReferences(info any, dir string) []string {
	var refs []string
	switch v := info.(type) {
	case []any:
		for _, e := range v {
			refs = append(refs, imageReferences(e, dir)...)
		}
	case map[string]any:
		for key, value := range v {
			name, isString := value.(string)
			switch {
			case !isString:
				refs = append(refs, imageReferences(value, dir)...)
			case key == "backing-filename" || key == "full-backing-filename" || key == "data-file" || key == "filename":
				if !filepath.IsAbs(name) && !strings.Contains(name, ":") {
					name = filepath.Join(dir, name)
				}
				refs = append(refs, name)
			}
		}
	}
	return refs
}
