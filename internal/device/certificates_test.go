package device

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"testing"
)

type certificateRestoreRunner struct {
	lease                            *CertificateLease
	changed, detached, lazy, removed bool
}

type android15CertificateRunner struct{ calls []string }

func (r *android15CertificateRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	command := strings.Join(args[2:], " ")
	r.calls = append(r.calls, command)
	switch command {
	case "shell id -u":
		return []byte("0"), nil
	case "shell getprop ro.build.version.sdk":
		return []byte("35"), nil
	default:
		return nil, fmt.Errorf("unexpected command: %s", command)
	}
}
func TestAndroid15CertificatePlanStopsBeforeUnverifiedMount(t *testing.T) {
	runner := &android15CertificateRunner{}
	lab := &Lab{manager: &Manager{options: Options{Runner: runner}}, Serial: "fixture"}
	_, err := lab.PlanCertificate(context.Background(), []byte("certificate"))
	if err == nil || !strings.Contains(err.Error(), "应用挂载命名空间") {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("unexpected commands: %v", runner.calls)
	}
}

func (r *certificateRestoreRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	command := strings.Join(args[2:], " ")
	switch command {
	case "shell cat /proc/self/mountinfo":
		if r.detached {
			return nil, nil
		}
		mountID := r.lease.MountID
		if r.changed {
			mountID = "other-mount"
		}
		return []byte(mountID + " 1 0:1 " + strings.TrimPrefix(r.lease.Directory, "/data") + "/roots " + systemCAStore + " rw - ext4 /dev/test rw\n"), nil
	case "shell cat " + systemCAStore + "/.baiz-owner":
		return []byte(r.lease.Owner), nil
	case "shell sh -c 'sha256sum /system/etc/security/cacerts/*'":
		return []byte(strings.Repeat("a", 64) + "  " + systemCAStore + "/11111111.0\n" + r.lease.FileSHA256 + "  " + systemCAStore + "/" + r.lease.Filename + "\n"), nil
	case "shell umount " + systemCAStore:
		return nil, errors.New("device or resource busy")
	case "shell umount -l " + systemCAStore:
		r.lazy = true
		r.detached = true
		return nil, nil
	case "shell rm -rf " + r.lease.Directory:
		r.removed = true
		return nil, nil
	default:
		return nil, errors.New("unexpected test command: " + command)
	}
}
func TestCertificateRestoreLazyDetachOnlyForUnchangedOwnedMount(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "owned-busy", true: "ownership-changed"}[changed], func(t *testing.T) {
			owner := strings.Repeat("b", 32)
			lease := &CertificateLease{Owner: owner, Directory: "/data/local/tmp/baiz-ca-" + owner, Filename: "22222222.0", FileSHA256: strings.Repeat("c", 64), MountID: "1088", Original: map[string]string{"11111111.0": strings.Repeat("a", 64)}}
			runner := &certificateRestoreRunner{lease: lease, changed: changed}
			lab := &Lab{manager: &Manager{options: Options{Runner: runner}}, binary: "fake-adb", Serial: "emulator-5554", Emulator: true}
			err := lab.RestoreCertificate(context.Background(), lease)
			if changed {
				if err == nil || runner.lazy || runner.removed {
					t.Fatal("modified mount was touched", err)
				}
			} else if err != nil || !runner.lazy || !runner.removed {
				t.Fatal("owned busy mount not restored", err)
			}
		})
	}
}

func testCertificatePEM(t *testing.T) ([]byte, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Synthetic shared CA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw}), parsed
}

type sharedCertificateRunner struct {
	owner, mountID string
	files          map[string]string
	lease          *CertificateLease
	calls          []string
	script         string
}

func (r *sharedCertificateRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	cmd := strings.Join(args[2:], " ")
	r.calls = append(r.calls, cmd)
	switch {
	case cmd == "shell id -u":
		return []byte("0"), nil
	case cmd == "shell getprop ro.build.version.sdk":
		return []byte("33"), nil
	case cmd == "shell cat /proc/self/mountinfo":
		return []byte(r.mountID + " 1 0:1 /local/tmp/baiz-ca-" + r.owner + "/roots " + systemCAStore + " rw - ext4 /dev/test rw\n"), nil
	case cmd == "shell cat "+systemCAStore+"/.baiz-owner":
		return []byte(r.owner), nil
	case cmd == "shell sh -c 'sha256sum /system/etc/security/cacerts/*'":
		out := ""
		for name, sum := range r.files {
			out += sum + "  " + systemCAStore + "/" + name + "\n"
		}
		return []byte(out), nil
	case strings.HasPrefix(cmd, "shell mkdir -p -m 700 "), strings.HasPrefix(cmd, "shell rm -rf "):
		return nil, nil
	case strings.HasPrefix(cmd, "push "):
		if strings.HasSuffix(args[len(args)-1], "/install.sh") {
			data, err := os.ReadFile(args[len(args)-2])
			if err != nil {
				return nil, err
			}
			r.script = string(data)
		}
		return nil, nil
	case strings.HasPrefix(cmd, "shell sh /data/local/tmp/baiz-ca-"):
		if !strings.Contains(r.script, "set -C") || strings.Contains(r.script, "mount --bind") {
			return nil, errors.New("shared store script was destructive")
		}
		r.files[r.lease.Filename] = r.lease.FileSHA256
		return nil, nil
	case strings.HasPrefix(cmd, "shell rm -f "+systemCAStore+"/"):
		delete(r.files, strings.TrimPrefix(cmd, "shell rm -f "+systemCAStore+"/"))
		return nil, nil
	}
	return nil, errors.New("unexpected shared certificate command: " + cmd)
}
func TestSharedBaizCertificateStoreAddsAndRestoresOnlyItsOwnCA(t *testing.T) {
	certificate, parsed := testCertificatePEM(t)
	subject := md5.Sum(parsed.RawSubject)
	existing := fmt.Sprintf("%08x.0", binary.LittleEndian.Uint32(subject[:4]))
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprint(changed), func(t *testing.T) {
			r := &sharedCertificateRunner{owner: strings.Repeat("a", 32), mountID: "777", files: map[string]string{existing: strings.Repeat("c", 64)}}
			l := &Lab{manager: &Manager{options: Options{Runner: r}}, binary: "fake-adb", Serial: "emulator-5554", Emulator: true}
			lease, err := l.PlanCertificate(context.Background(), certificate)
			if err != nil {
				t.Fatal(err)
			}
			r.lease = lease
			if lease.SharedMountOwner != r.owner || lease.MountID != "777" || lease.Filename == existing {
				t.Fatal("shared owner/collision not handled", lease)
			}
			if err = l.InstallCertificate(context.Background(), lease, certificate); err != nil {
				t.Fatal(err)
			}
			if ok, err := l.CertificateInstalled(context.Background(), lease, certificate); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if changed {
				r.mountID = "888"
			}
			err = l.RestoreCertificate(context.Background(), lease)
			if (err != nil) != changed {
				t.Fatal(err)
			}
			if r.files[existing] != strings.Repeat("c", 64) {
				t.Fatal("old CA changed")
			}
			if !changed && len(r.files) != 1 {
				t.Fatal("new CA leaked", r.files)
			}
			for _, cmd := range r.calls {
				if strings.Contains(cmd, "umount") || strings.Contains(cmd, "mount --bind") {
					t.Fatal("existing CA mount changed", cmd)
				}
			}
		})
	}
}

type suCertificateRunner struct {
	lease   *CertificateLease
	files   map[string]string
	script  string
	calls   []string
	mounted bool
	denied  bool
	probes  int
}

func (r *suCertificateRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	cmd := strings.Join(args[2:], " ")
	r.calls = append(r.calls, cmd)
	switch {
	case cmd == "shell id -u":
		return []byte("2000"), nil
	case cmd == "shell su -c id -u":
		r.probes++
		if r.denied {
			return []byte("Permission denied"), errors.New("exit status 1")
		}
		return []byte("0\n"), nil
	case cmd == "shell getprop ro.build.version.sdk":
		return []byte("30"), nil
	case cmd == "shell cat /proc/self/mountinfo":
		// Magisk exposes module-modified certificates through a tmpfs mirror
		// whose mount root equals the mount point; the Baiz lease stacks on top.
		out := "856 31 0:30 " + systemCAStore + " " + systemCAStore + " rw shared:258 - tmpfs worker ro\n"
		if r.mounted {
			out += "901 1 0:1 /local/tmp/baiz-ca-" + r.lease.Owner + "/roots " + systemCAStore + " rw shared:27 - ext4 /dev/test rw\n"
		}
		return []byte(out), nil
	case cmd == "shell cat "+systemCAStore+"/.baiz-owner":
		return []byte(r.lease.Owner), nil
	case cmd == "shell sh -c 'sha256sum /system/etc/security/cacerts/*'":
		out := ""
		for name, sum := range r.files {
			out += sum + "  " + systemCAStore + "/" + name + "\n"
		}
		return []byte(out), nil
	case strings.HasPrefix(cmd, "shell mkdir -p -m 700 "):
		return nil, nil
	case strings.HasPrefix(cmd, "push "):
		if strings.HasSuffix(args[len(args)-1], "/install.sh") {
			data, err := os.ReadFile(args[len(args)-2])
			if err != nil {
				return nil, err
			}
			r.script = string(data)
		}
		return nil, nil
	case strings.HasPrefix(cmd, "shell su -c sh /data/local/tmp/baiz-ca-"):
		if !strings.Contains(r.script, "mount --bind") || !strings.Contains(r.script, ".baiz-owner") {
			return nil, errors.New("install script missing ownership marker")
		}
		r.mounted = true
		r.files[r.lease.Filename] = r.lease.FileSHA256
		return nil, nil
	case cmd == "shell su -c umount "+systemCAStore:
		if !r.mounted {
			return []byte("not mounted"), errors.New("exit status 1")
		}
		r.mounted = false
		delete(r.files, r.lease.Filename)
		return nil, nil
	case r.lease != nil && cmd == "shell su -c rm -rf "+r.lease.Directory:
		return nil, nil
	}
	return nil, errors.New("unexpected su certificate command: " + cmd)
}

// A rooted physical device has no adbd root, so every certificate mutation
// must go through su while adb shell keeps ownership of the push staging.
func TestPhysicalCertificateUsesSuForPlanInstallAndRestore(t *testing.T) {
	certificate, _ := testCertificatePEM(t)
	r := &suCertificateRunner{files: map[string]string{"0badc0de.0": strings.Repeat("a", 64)}}
	l := &Lab{manager: &Manager{options: Options{Runner: r}}, binary: "fake-adb", Serial: "FA81Z1A03239"}
	lease, err := l.PlanCertificate(context.Background(), certificate)
	if err != nil {
		t.Fatal(err)
	}
	r.lease = lease
	if !l.RootAvailable(context.Background()) || r.probes != 1 {
		t.Fatal("root grant was not probed once and cached", r.probes)
	}
	if err = l.InstallCertificate(context.Background(), lease, certificate); err != nil {
		t.Fatal(err)
	}
	if !r.mounted || r.files[lease.Filename] != lease.FileSHA256 {
		t.Fatal("certificate was not installed through su", r.calls)
	}
	if err = l.RestoreCertificate(context.Background(), lease); err != nil {
		t.Fatal(err)
	}
	if r.mounted || len(r.files) != 1 {
		t.Fatal("certificate lease was not restored", r.files)
	}
	var privileged int
	for _, cmd := range r.calls {
		if strings.HasPrefix(cmd, "shell umount") || strings.HasPrefix(cmd, "shell rm ") || strings.HasPrefix(cmd, "shell sh /data/local/tmp/") {
			t.Fatal("physical mutation bypassed su", cmd)
		}
		if strings.HasPrefix(cmd, "shell su -c umount ") || strings.HasPrefix(cmd, "shell su -c rm -rf ") {
			privileged++
		}
	}
	if privileged != 2 {
		t.Fatal("expected su-backed umount and rm", r.calls)
	}
}

type mountFixtureRunner struct {
	mountinfo string
	lease     *CertificateLease
	removed   bool
}

func (r *mountFixtureRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	cmd := strings.Join(args[2:], " ")
	switch {
	case cmd == "shell su -c id -u":
		return []byte("0\n"), nil
	case cmd == "shell getprop ro.build.version.sdk":
		return []byte("30"), nil
	case cmd == "shell cat /proc/self/mountinfo":
		return []byte(r.mountinfo), nil
	case cmd == "shell cat "+systemCAStore+"/.baiz-owner":
		return nil, errors.New("no Baiz marker")
	case r.lease != nil && cmd == "shell su -c rm -rf "+r.lease.Directory:
		r.removed = true
		return nil, nil
	}
	return nil, errors.New("unexpected mount fixture command: " + cmd)
}

func overlayMountInfo() string {
	return "856 31 0:30 " + systemCAStore + " " + systemCAStore + " rw shared:258 - tmpfs worker ro\n"
}

func TestForeignCertificateMountIsRefused(t *testing.T) {
	certificate, _ := testCertificatePEM(t)
	runner := &mountFixtureRunner{mountinfo: "700 1 0:1 /local/tmp/other-certs " + systemCAStore + " rw - ext4 /dev/test rw\n"}
	l := &Lab{manager: &Manager{options: Options{Runner: runner}}, binary: "fake-adb", Serial: "FA81Z1A03239"}
	if _, err := l.PlanCertificate(context.Background(), certificate); err == nil || !strings.Contains(err.Error(), "其他挂载") {
		t.Fatal("foreign certificate mount was not refused", err)
	}
}

func TestCertificateRestoreSkipsPlatformOverlayAndCleansLease(t *testing.T) {
	owner := strings.Repeat("d", 32)
	lease := &CertificateLease{Owner: owner, Directory: "/data/local/tmp/baiz-ca-" + owner, Filename: "22222222.0", FileSHA256: strings.Repeat("c", 64), MountID: "901", Original: map[string]string{"11111111.0": strings.Repeat("a", 64)}}
	runner := &mountFixtureRunner{mountinfo: overlayMountInfo(), lease: lease}
	l := &Lab{manager: &Manager{options: Options{Runner: runner}}, binary: "fake-adb", Serial: "FA81Z1A03239"}
	if err := l.RestoreCertificate(context.Background(), lease); err != nil || !runner.removed {
		t.Fatal("lease on a platform overlay was not cleaned", err, runner.removed)
	}
}

func TestCertificateRestoreRefusesLeaseCoveredByForeignMount(t *testing.T) {
	owner := strings.Repeat("e", 32)
	lease := &CertificateLease{Owner: owner, Directory: "/data/local/tmp/baiz-ca-" + owner, Filename: "22222222.0", FileSHA256: strings.Repeat("c", 64), MountID: "901", Original: map[string]string{"11111111.0": strings.Repeat("a", 64)}}
	mountinfo := "901 1 0:1 /local/tmp/baiz-ca-" + owner + "/roots " + systemCAStore + " rw - ext4 /dev/test rw\n" +
		"902 901 0:1 /local/tmp/other-certs " + systemCAStore + " rw - ext4 /dev/test rw\n"
	runner := &mountFixtureRunner{mountinfo: mountinfo, lease: lease}
	l := &Lab{manager: &Manager{options: Options{Runner: runner}}, binary: "fake-adb", Serial: "FA81Z1A03239"}
	if err := l.RestoreCertificate(context.Background(), lease); err == nil || !strings.Contains(err.Error(), "覆盖") {
		t.Fatal("covered lease was removed or hidden", err)
	}
	if runner.removed {
		t.Fatal("covered lease directory was deleted")
	}
}

func TestPhysicalCertificateRequiresSuGrant(t *testing.T) {
	certificate, _ := testCertificatePEM(t)
	r := &suCertificateRunner{denied: true}
	l := &Lab{manager: &Manager{options: Options{Runner: r}}, binary: "fake-adb", Serial: "FA81Z1A03239"}
	if _, err := l.PlanCertificate(context.Background(), certificate); err == nil || !strings.Contains(err.Error(), "su") {
		t.Fatal("missing su grant was not reported", err)
	}
	for _, cmd := range r.calls {
		if strings.Contains(cmd, "mkdir") || strings.Contains(cmd, "push") {
			t.Fatal("device mutated without root", cmd)
		}
	}
	r.denied = false
	if !l.RootAvailable(context.Background()) || r.probes != 2 {
		t.Fatal("a denied grant must be retried, not cached", r.probes)
	}
}
