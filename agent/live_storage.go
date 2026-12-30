package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// storageToCopy returns the options of virsh migrate that copy the VM's disks,
// and whether some are left out because the destination uses the same files. A
// copy would write to the disk that the VM is using. It is an error when a copy
// would write to the disk of another VM on the destination.
func storageToCopy(vmTarget, uri string) (args []string, shared bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	definition, err := virshRead(ctx, "dumpxml", vmTarget)
	if err != nil {
		return nil, false, fmt.Errorf("cannot read the VM definition: %w", err)
	}
	var domain struct {
		UUID  string `xml:"uuid"`
		Disks []struct {
			Type   string `xml:"type,attr"`
			Device string `xml:"device,attr"`
			Source struct {
				File   string `xml:"file,attr"`
				Dev    string `xml:"dev,attr"`
				Pool   string `xml:"pool,attr"`
				Volume string `xml:"volume,attr"`
			} `xml:"source"`
			Target struct {
				Dev string `xml:"dev,attr"`
			} `xml:"target"`
			ReadOnly  *struct{} `xml:"readonly"`
			Shareable *struct{} `xml:"shareable"`
		} `xml:"devices>disk"`
	}
	if err := xml.Unmarshal(definition, &domain); err != nil {
		return nil, false, fmt.Errorf("cannot read the VM definition: %w", err)
	}
	dst := tlsVirsh(ctx, uri)
	pools, err := poolsByPath(dst)
	if err != nil {
		return nil, false, fmt.Errorf("cannot list the storage pools of the destination: %w", err)
	}
	var targets []string
	inTheWay := map[string]string{} // files that the destination has or may have, and the disks
	folders := map[string]destinationFolder{}
	for _, d := range domain.Disks {
		if d.Device == "cdrom" || d.Device == "floppy" || d.ReadOnly != nil || d.Shareable != nil {
			continue // libvirt does not copy these either
		}
		path := cmp.Or(d.Source.File, d.Source.Dev)
		switch d.Type {
		case "network":
			shared = true
			continue
		case "volume":
			out, err := virshRead(ctx, "vol-path", "--pool", d.Source.Pool, d.Source.Volume)
			if err != nil {
				return nil, false, fmt.Errorf("cannot find disk %s: %w", d.Target.Dev, err)
			}
			path = strings.TrimSpace(string(out))
		}
		dir := filepath.Dir(path)
		folder, checked := folders[dir]
		if !checked {
			folder, err = checkFolder(dst, dir, pools[dir])
			if err != nil {
				return nil, false, fmt.Errorf("disk %s is on network storage, and it cannot be checked whether the destination uses the same: %w. "+
					"If it does, turn off copying the storage. If not, give the destination a storage pool for %s, or migrate offline", d.Target.Dev, err, dir)
			}
			folders[dir] = folder
		}
		if folder.shared {
			shared = true
			continue
		}
		if !folder.lacks(dst, filepath.Base(path)) {
			if strings.HasPrefix(path, "/dev/") {
				same, err := sameDevice(dst, path)
				if err != nil {
					return nil, false, fmt.Errorf("disk %s is the block device %s, and it cannot be checked whether the destination uses the same: %w. "+
						"If both hosts share it, turn off copying the storage. If not, give both hosts a storage pool with this device, or migrate offline", d.Target.Dev, path, err)
				}
				if same {
					shared = true
					continue
				}
			}
			inTheWay[filepath.Clean(path)] = d.Target.Dev
		}
		targets = append(targets, d.Target.Dev)
	}
	if len(inTheWay) > 0 {
		vm, path, err := destinationDiskUser(dst, strings.TrimSpace(domain.UUID), inTheWay)
		if err != nil {
			return nil, false, fmt.Errorf("cannot check whether a VM of the destination uses the same disk files: %w", err)
		}
		if vm != "" {
			return nil, false, fmt.Errorf("on the destination, the VM %s uses the file %s, and the copy of disk %s would overwrite it. Migrate offline, which gives the disk another name there", vm, path, inTheWay[path])
		}
	}
	switch {
	case len(targets) == 0 && shared:
		return nil, true, nil
	case shared:
		return []string{"--copy-storage-all", "--migrate-disks", strings.Join(targets, ",")}, true, nil
	}
	return []string{"--copy-storage-all"}, false, nil
}

// poolsByPath has the names of the active pools by their folder.
func poolsByPath(virsh virshFunc) (map[string]string, error) {
	names, err := virsh("pool-list", "--name")
	if err != nil {
		return nil, err
	}
	pools := map[string]string{}
	for _, name := range virshNames(names) {
		definition, err := virsh("pool-dumpxml", name)
		if err != nil {
			continue // stopped or deleted since
		}
		var pool struct {
			Path string `xml:"target>path"`
		}
		if xml.Unmarshal([]byte(definition), &pool) == nil && pool.Path != "" {
			pools[filepath.Clean(pool.Path)] = name
		}
	}
	return pools, nil
}

// destinationFolder is what is known about a folder on the destination.
type destinationFolder struct {
	pool      string
	refreshed bool // libvirt there knows its files
	shared    bool // it is the same folder as on this host
}

// lacks is true when the folder has no such file for certain.
func (f destinationFolder) lacks(dst virshFunc, name string) bool {
	if !f.refreshed {
		return false
	}
	_, err := dst("vol-info", "--pool", f.pool, name)
	return err != nil && strings.Contains(err.Error(), "failed to get vol")
}

// sameDevice tells whether a path is the same block device on both hosts, such
// as a LUN or a logical volume on one. QEMU's lock does not work between hosts
// there, so a copy onto itself would undo what the VM writes meanwhile. libvirt
// reads the key of a volume from the device: the UUID of a logical volume, the
// ID of a SCSI disk. Where it has none, the key is the path.
func sameDevice(dst virshFunc, path string) (bool, error) {
	var keys [2]string
	for i, virsh := range []virshFunc{localVirsh, dst} {
		pool, err := virsh("vol-pool", path)
		if err != nil {
			if strings.Contains(err.Error(), "failed to get vol") {
				return false, errors.New("it is in no active storage pool of " + []string{"this host", "the destination"}[i])
			}
			return false, err
		}
		if _, err := virsh("pool-refresh", pool); err != nil { // the volume may have been made anew
			return false, err
		}
		if keys[i], err = virsh("vol-key", path); err != nil {
			return false, err
		}
		if keys[i] == "" || strings.HasPrefix(keys[i], "/") {
			return false, errors.New("libvirt finds no ID on the device")
		}
	}
	return keys[0] == keys[1], nil
}

// checkFolder looks at the pool of the destination for dir. A new volume there
// appears here if both are the same folder. It is an error when that cannot be
// found out for network storage. For local storage libvirt says what is wrong
// with the pool.
func checkFolder(dst virshFunc, dir, pool string) (destinationFolder, error) {
	f := destinationFolder{pool: pool}
	err := errors.New("it has no active storage pool for " + dir)
	if pool != "" {
		// libvirt creates the files for copied disks only when it knows no volume
		// of that name, and one whose file was deleted stays on its list.
		if _, err := dst("pool-refresh", pool); err != nil {
			log.Printf("migrate: refresh of the pool %s on the destination: %v", pool, err)
		} else {
			f.refreshed = true
		}
	}
	if strings.HasPrefix(dir, "/dev/") {
		return f, nil // no files, see sameDevice
	}
	if pool != "" {
		probe := "kvm-center-" + rand.Text() + ".tmp"
		if _, err = dst("vol-create-as", pool, probe, "1", "--format", "raw"); err == nil {
			_, missing := os.Lstat(filepath.Join(dir, probe))
			if _, err := dst("vol-delete", "--pool", pool, probe); err != nil {
				log.Printf("migrate: delete %s from the pool %s on the destination: %v", probe, pool, err)
			}
			f.shared = missing == nil
			return f, nil
		}
	}
	if onNetworkStorage(dir) {
		return f, err
	}
	return f, nil
}

// destinationDiskUser looks for a VM of the destination, other than the one that
// moves, that uses one of the paths, also as the base of its disk.
func destinationDiskUser(dst virshFunc, except string, paths map[string]string) (vm, path string, err error) {
	uuids, err := dst("list", "--all", "--uuid")
	if err != nil {
		return "", "", err
	}
	for _, uuid := range strings.Fields(uuids) {
		if strings.EqualFold(uuid, except) {
			continue
		}
		var used []string
		name := uuid
		for _, args := range [][]string{{"dumpxml", uuid}, {"dumpxml", "--inactive", uuid}} {
			definition, err := dst(args...)
			if err != nil {
				return "", "", err
			}
			files, err := namedDisks(dst, definition, &name)
			if err != nil {
				return "", "", err
			}
			used = append(used, files...)
		}
		for seen := map[string]bool{}; len(used) > 0; used = used[1:] {
			file := filepath.Clean(used[0])
			if seen[file] {
				continue
			}
			seen[file] = true
			if _, ok := paths[file]; ok {
				return name, file, nil
			}
			var volume struct {
				Base string `xml:"backingStore>path"`
			}
			if out, err := dst("vol-dumpxml", file); err == nil && xml.Unmarshal([]byte(out), &volume) == nil && volume.Base != "" {
				used = append(used, volume.Base)
			}
		}
	}
	return "", "", nil
}

// namedDisks returns the files and devices that a definition names.
func namedDisks(virsh virshFunc, definition string, name *string) (paths []string, err error) {
	type source struct {
		File   string `xml:"file,attr"`
		Dev    string `xml:"dev,attr"`
		Pool   string `xml:"pool,attr"`
		Volume string `xml:"volume,attr"`
	}
	type layer struct {
		Source source `xml:"source"`
		Base   *layer `xml:"backingStore"`
	}
	var domain struct {
		Name  string  `xml:"name"`
		Disks []layer `xml:"devices>disk"`
	}
	if err := xml.Unmarshal([]byte(definition), &domain); err != nil {
		return nil, err
	}
	*name = domain.Name
	for _, d := range domain.Disks {
		for l := &d; l != nil; l = l.Base {
			path := cmp.Or(l.Source.File, l.Source.Dev)
			if l.Source.Volume != "" {
				path, _ = virsh("vol-path", "--pool", l.Source.Pool, l.Source.Volume) // fails when the VM cannot use it either
			}
			if path != "" {
				paths = append(paths, path)
			}
		}
	}
	return paths, nil
}

// onNetworkStorage knows the file systems that libvirt takes for shared, and FUSE.
func onNetworkStorage(dir string) bool {
	var st syscall.Statfs_t
	if statfs(dir, &st) != nil {
		return false
	}
	switch uint32(st.Type) {
	case 0x6969, 0xfe534d42, 0xff534d42, 0x517b, // nfs, smb2, cifs, smb
		0x01161970, 0x7461636f, 0x00c36400, 0x47504653, 0x65735546: // gfs2, ocfs2, ceph, gpfs, fuse
		return true
	}
	return false
}
