package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	_, listing, err := verifyArchive(filepath.Join(opts.distDir, name), name, "linux", "amd64")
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
	if _, _, err := verifyArchive(filepath.Join(opts.distDir, name), name, "linux", "arm64"); err == nil {
		t.Error("架构或包名不符时应失败")
	}
	if !strings.Contains(out.String(), "SHA256SUMS 回读校验通过") {
		t.Errorf("输出缺少校验和: %s", out.String())
	}
}

// 发布依赖可复现构建：registry.json 中的 sha256 必须能在任意时间、任意目录重新构建得到。
func TestPackIsReproducible(t *testing.T) {
	var sums []string
	for range 2 {
		dir := t.TempDir() // 目录与文件 mtime 都不同
		writeFiles(t, dir, map[string]string{
			manifestName:    baseManifest + iframeUI,
			"go.mod":        "module demo\n\ngo 1.27\n",
			"main.go":       "package main\n\nfunc main() {}\n",
			"ui/panel.html": "<html></html>",
		})
		if err := os.Chtimes(filepath.Join(dir, "ui/panel.html"), time.Time{}, time.Unix(int64(1e9+len(sums)), 0)); err != nil {
			t.Fatal(err)
		}
		opts := demoOptions(t)
		if err := run([]string{dir}, opts, io.Discard); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(opts.distDir, "Demo-0.1.0-linux-amd64.tar.gz")
		sum, err := fileSHA256(p)
		if err != nil {
			t.Fatal(err)
		}
		sums = append(sums, sum)
		checkFixedHeaders(t, p)
	}
	if sums[0] != sums[1] {
		t.Errorf("两次打包的 sha256 不同: %v", sums)
	}
}

// 发布者机器上的 Go 环境变量或 go env -w 设置不得改变产物。
func TestPackIgnoresGoEnvironment(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		manifestName: baseManifest,
		"go.mod":     "module demo\n\ngo 1.27\n",
		"main.go":    "package main\n\nfunc main() { println(name) }\n",
		"a.go":       "//go:build !custom\n\npackage main\n\nconst name = \"default\"\n",
		"b.go":       "//go:build custom\n\npackage main\n\nconst name = \"custom\"\n",
	})
	pack := func(t *testing.T) string {
		opts := demoOptions(t)
		if err := run([]string{dir}, opts, io.Discard); err != nil {
			t.Fatal(err)
		}
		sum, err := fileSHA256(filepath.Join(opts.distDir, "Demo-0.1.0-linux-amd64.tar.gz"))
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	want := pack(t)
	for name, set := range map[string]func(t *testing.T){
		"GOAMD64 环境变量": func(t *testing.T) { t.Setenv("GOAMD64", "v3") },
		"GOFLAGS 环境变量": func(t *testing.T) { t.Setenv("GOFLAGS", "-tags=custom") },
		"go env -w 配置": func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "env")
			if err := os.WriteFile(f, []byte("GOAMD64=v3\nGOFLAGS=-tags=custom\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GOENV", f)
		},
	} {
		t.Run(name, func(t *testing.T) {
			set(t)
			if got := pack(t); got != want {
				t.Errorf("产物受环境影响: %s != %s", got, want)
			}
		})
	}
}

func checkFixedHeaders(t *testing.T, p string) {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	if !gz.ModTime.IsZero() || gz.Name != "" || gz.Comment != "" {
		t.Errorf("gzip 头不固定: %+v", gz.Header)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if !h.ModTime.Equal(archiveTime) || h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" {
			t.Errorf("tar 头不固定: %+v", h)
		}
	}
}

func TestRegistry(t *testing.T) {
	t.Chdir(t.TempDir())
	writeFiles(t, ".", map[string]string{
		"go.mod":                     "module demo\n\ngo 1.27\n",
		"plugins/demo/main.go":       "package main\n\nfunc main() {}\n",
		"plugins/demo/manifest.yaml": baseManifest + "description: a<b\nmin_core_version: \"1.0.2\"\npermissions:\n  - kv:read\n",
	})
	dirs := []string{"plugins/demo"}
	const stamp = "2026-01-02T03:04:05Z"

	if _, err := buildRegistry(dirs, "dist", stamp); err == nil {
		t.Fatal("dist/ 中没有包时应失败")
	}
	opts := options{distDir: "dist", goos: "linux", goarch: "amd64"}
	if err := run([]string{"all"}, opts, io.Discard); err != nil {
		t.Fatal(err)
	}
	raw, err := buildRegistry(dirs, "dist", stamp)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyRegistry(raw, dirs, "dist"); err != nil {
		t.Fatal(err)
	}
	sum, err := fileSHA256("dist/Demo-0.1.0-linux-amd64.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"url": "https://github.com/lml249/mp-neo-go-plugins/releases/download/Demo-v0.1.0/Demo-0.1.0-linux-amd64.tar.gz"`,
		`"sha256": "` + sum + `"`, `"updated_at": "` + stamp + `"`, `"description": "a<b"`, `"min_core_version": "1.0.2"`, `"kv:read"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("registry 缺少 %s:\n%s", want, raw)
		}
	}

	for name, bad := range map[string]string{
		"sha256 不符": strings.Replace(string(raw), sum, strings.Repeat("0", 64), 1),
		"版本不符":      strings.Replace(string(raw), `"version": "0.1.0"`, `"version": "0.1.1"`, 1),
		"未知字段":      strings.Replace(string(raw), `"plugins"`, `"x": 1, "plugins"`, 1),
	} {
		if verifyRegistry([]byte(bad), dirs, "dist") == nil {
			t.Errorf("%s 时自检应失败", name)
		}
	}

	// manifest 改了但没有重新打包。
	writeFiles(t, ".", map[string]string{"plugins/demo/manifest.yaml": baseManifest + "description: changed\n"})
	if _, err := buildRegistry(dirs, "dist", stamp); err == nil || !strings.Contains(err.Error(), "重新打包") {
		t.Errorf("包过期时应失败，err=%v", err)
	}
}

func TestRunRegistryKeepsPublishedVersionsImmutable(t *testing.T) {
	t.Chdir(t.TempDir())
	manifest := func(version string) string {
		return strings.Replace(baseManifest, "version: 0.1.0", "version: "+version, 1)
	}
	source := func(msg string) string {
		return "package main\n\nfunc main() { println(\"" + msg + "\") }\n"
	}
	writeFiles(t, ".", map[string]string{
		"go.mod":                     "module demo\n\ngo 1.27\n",
		"plugins/demo/main.go":       source("one"),
		"plugins/demo/manifest.yaml": manifest("0.1.0"),
	})
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "x"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	opts := options{distDir: "dist", goos: registryGOOS, goarch: registryGOARCH}
	read := func() string {
		raw, err := os.ReadFile(registryFile)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	// 首次生成；dist/ 为空，说明会自行打包。
	if err := runRegistry(opts, io.Discard); err != nil {
		t.Fatal(err)
	}
	first := read()

	// 同版本、同产物：通过且内容不变。
	if err := runRegistry(opts, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != first {
		t.Errorf("重复生成的内容不同:\n%s", got)
	}

	// 同版本、只改源码：必须失败，且不动现有索引。
	writeFiles(t, ".", map[string]string{"plugins/demo/main.go": source("two")})
	if err := runRegistry(opts, io.Discard); err == nil || !strings.Contains(err.Error(), "该版本已发布，产物发生变化，请先升级版本号") {
		t.Fatalf("err = %v", err)
	}
	if got := read(); got != first {
		t.Errorf("失败时不应改写索引:\n%s", got)
	}

	// 升级版本号后写入新产物。
	writeFiles(t, ".", map[string]string{"plugins/demo/manifest.yaml": manifest("0.1.1")})
	if err := runRegistry(opts, io.Discard); err != nil {
		t.Fatal(err)
	}
	sum, err := fileSHA256("dist/Demo-0.1.1-linux-amd64.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if got := read(); !strings.Contains(got, `"version": "0.1.1"`) || !strings.Contains(got, sum) {
		t.Errorf("新版本未写入:\n%s", got)
	}
}

func TestCheckPublishedRejectsSizeChangeAndCorruptIndex(t *testing.T) {
	index := func(size string) []byte {
		return []byte(`{"plugins":[{"id":"Demo","version":"0.1.0","artifacts":{"linux/amd64":{"sha256":"aa","size":` + size + `}}}]}`)
	}
	if err := checkPublished(index("1"), index("1")); err != nil {
		t.Error(err)
	}
	if checkPublished(index("1"), index("2")) == nil {
		t.Error("size 变化时应失败")
	}
	if checkPublished([]byte("{"), index("1")) == nil {
		t.Error("现有索引损坏时应失败，不能当作首次生成")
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
			_, _, err := verifyArchive(p, tc.archive, "linux", "amd64")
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
