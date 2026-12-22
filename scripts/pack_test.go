package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const baseManifest = `api_version: 1
runtime: binary
id: Demo
name: Demo
version: 0.1.0
binary: demo
`

const iframeUI = `ui:
  mode: hybrid
  iframe_entry: ui/panel.html
permissions:
  - ui:esm
`

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func demoOptions(t *testing.T) options {
	return options{distDir: filepath.Join(t.TempDir(), "dist"), goos: "linux", goarch: "amd64"}
}

func TestPackFailsWhenIframeEntryMissing(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		manifestName: baseManifest + iframeUI,
		"go.mod":     "module demo\n\ngo 1.27\n",
		"main.go":    "package main\n\nfunc main() {}\n",
	})
	opts := demoOptions(t)
	err := run([]string{dir}, opts, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "ui/panel.html") {
		t.Fatalf("引用不存在的 iframe_entry 时打包必须失败，err=%v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(opts.distDir, "*")); len(left) != 0 {
		t.Errorf("失败后不应留下产物: %v", left)
	}
}

func TestCheckSourceRejects(t *testing.T) {
	cases := []struct {
		name, manifest, wantErr string
		setup                   func(t *testing.T, dir string)
	}{
		{"缺少 ui:esm 权限", baseManifest + "ui:\n  mode: hybrid\n  iframe_entry: ui/panel.html\n", "ui:esm", nil},
		{"esm 模式缺入口", baseManifest + "ui:\n  mode: esm\npermissions: [ui:esm]\n", "esm_entry", nil},
		{"hybrid 模式缺入口", baseManifest + "ui:\n  mode: hybrid\npermissions: [ui:esm]\n", "至少填一个", nil},
		{"入口为空文件", baseManifest + iframeUI, "非空普通文件", func(t *testing.T, dir string) {
			writeFiles(t, dir, map[string]string{"ui/panel.html": ""})
		}},
		{"入口为符号链接", baseManifest + iframeUI, "符号链接", func(t *testing.T, dir string) {
			writeFiles(t, dir, map[string]string{"real.html": "x", "ui/keep": "x"})
			if err := os.Symlink("../real.html", filepath.Join(dir, "ui", "panel.html")); err != nil {
				t.Fatal(err)
			}
		}},
		{"本地 icon 不存在", baseManifest + "icon: assets/icon.png\n", "icon.png", nil},
		{"icon 越界", baseManifest + "icon: ../icon.png\n", "不安全", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{manifestName: tc.manifest})
			if tc.setup != nil {
				tc.setup(t, dir)
			}
			if _, err := checkSource(dir); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, 期望包含 %q", err, tc.wantErr)
			}
		})
	}
}

func TestCheckSourceRejectsReferenceInExcludedDir(t *testing.T) {
	for _, ref := range []string{"ui/src/panel.html", "ui/src/a/panel.html", "ui/node_modules/a/panel.html", "ui/.vite/panel.html", "assets/.git/panel.html"} {
		t.Run(ref, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{
				manifestName: baseManifest + strings.Replace(iframeUI, "ui/panel.html", ref, 1),
				ref:          "<html></html>",
			})
			if _, err := checkSource(dir); err == nil || !strings.Contains(err.Error(), "不打包的目录") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestPackProducesVerifiedArchive(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		manifestName:             baseManifest + iframeUI + "icon: https://example.com/i.png\n",
		"go.mod":                 "module demo\n\ngo 1.27\n",
		"cmd/demo/main.go":       "package main\n\nfunc main() {}\n",
		"ui/panel.html":          "<html></html>",
		"ui/._panel.html":        "junk",
		"ui/.DS_Store":           "junk",
		"ui/src/app.ts":          "src",
		"ui/node_modules/a/a.js": "dep",
		"assets/a.txt":           "a",
		"README.md":              "not packed",
	})
	if err := os.Symlink("panel.html", filepath.Join(dir, "ui", "link.html")); err != nil {
		t.Fatal(err)
	}
	opts := demoOptions(t)
	var out bytes.Buffer
	if err := run([]string{dir}, opts, &out); err != nil {
		t.Fatal(err)
	}
	name := "Demo-0.1.0-linux-amd64.tar.gz"
	listing, err := verifyArchive(filepath.Join(opts.distDir, name), name, "linux", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range listing {
		f := strings.Fields(l)
		names = append(names, f[0]+" "+f[2])
	}
	want := "0644 assets/a.txt,0755 demo,0644 manifest.yaml,0644 ui/panel.html"
	if got := strings.Join(names, ","); got != want {
		t.Errorf("包内文件 = %s\nwant %s", got, want)
	}
	if _, err := verifyArchive(filepath.Join(opts.distDir, name), name, "linux", "arm64"); err == nil {
		t.Error("架构或包名不符时应失败")
	}
	if !strings.Contains(out.String(), "SHA256SUMS 回读校验通过") {
		t.Errorf("输出缺少校验和: %s", out.String())
	}
}

// fakeELF 构造仅含文件头的最小 64 位 ELF。
func fakeELF(machine uint16) string {
	h := make([]byte, 64)
	copy(h, "\x7fELF\x02\x01\x01")
	binary.LittleEndian.PutUint16(h[16:], 2)
	binary.LittleEndian.PutUint16(h[18:], machine)
	binary.LittleEndian.PutUint32(h[20:], 1)
	binary.LittleEndian.PutUint16(h[52:], 64)
	return string(h)
}

func TestVerifyArchiveRejectsTampered(t *testing.T) {
	const amd64 = 62
	name := "Demo-0.1.0-linux-amd64.tar.gz"
	type entry struct {
		hdr  tar.Header
		body string
	}
	reg := func(n string, mode int64, body string) entry {
		return entry{tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: mode, Size: int64(len(body))}, body}
	}
	manifest := reg(manifestName, 0o644, baseManifest)
	bin := reg("demo", 0o755, fakeELF(amd64))

	cases := []struct {
		name, archive, wantErr string
		entries                []entry
	}{
		{"正常", name, "", []entry{manifest, bin}},
		{"缺 manifest", name, "manifest.yaml", []entry{bin}},
		{"包名版本不符", "Demo-0.2.0-linux-amd64.tar.gz", "不一致", []entry{manifest, bin}},
		{"缺二进制", name, "缺少二进制", []entry{manifest}},
		{"无可执行位", name, "可执行位", []entry{manifest, reg("demo", 0o644, fakeELF(amd64))}},
		{"非 ELF", name, "ELF", []entry{manifest, reg("demo", 0o755, "#!/bin/sh\n")}},
		{"架构不符", name, "架构", []entry{manifest, reg("demo", 0o755, fakeELF(183))}},
		{"引用文件缺失", name, "ui/panel.html", []entry{reg(manifestName, 0o644, baseManifest+iframeUI), bin}},
		{"绝对路径", name, "不安全", []entry{manifest, bin, reg("/etc/x", 0o644, "x")}},
		{"上级目录", name, "不安全", []entry{manifest, bin, reg("ui/../../x", 0o644, "x")}},
		{"符号链接", name, "非普通文件", []entry{manifest, bin, {hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: "ui/l", Linkname: "/etc/passwd"}}}},
		{"AppleDouble", name, "垃圾文件", []entry{manifest, bin, reg("ui/._a", 0o644, "x")}},
		{"DS_Store", name, "垃圾文件", []entry{manifest, bin, reg("ui/.DS_Store", 0o644, "x")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			tw := tar.NewWriter(gz)
			for _, e := range tc.entries {
				if err := tw.WriteHeader(&e.hdr); err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(tw, e.body); err != nil {
					t.Fatal(err)
				}
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(t.TempDir(), "a.tar.gz")
			if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := verifyArchive(p, tc.archive, "linux", "amd64")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, 期望包含 %q", err, tc.wantErr)
			}
		})
	}
}
