// pack 按 manifest.yaml 构建并打包插件，再重新打开产物逐项自检。
//
// 用法（在仓库根目录）：
//
//	go run ./scripts/pack.go all | <插件目录>...   打包并生成 dist/SHA256SUMS
//	go run ./scripts/pack.go registry             打包全部插件并生成 registry.json
//
// 目标平台默认 linux/amd64，可用环境变量 GOOS_TARGET / GOARCH_TARGET 覆盖
// （不使用 GOOS/GOARCH，否则 go run 会把本工具自身也交叉编译）。
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	manifestName = "manifest.yaml"

	registryFile = "registry.json"
	registryName = "lml249 MP Neo Go 插件源"
	releaseBase  = "https://github.com/lml249/mp-neo-go-plugins/releases/download"

	// 插件源只发布这一个平台。
	registryGOOS   = "linux"
	registryGOARCH = "amd64"
)

// archiveTime 固定包内时间戳，使相同输入得到相同的包。
var archiveTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

var elfMachines = map[string]elf.Machine{
	"386":     elf.EM_386,
	"amd64":   elf.EM_X86_64,
	"arm":     elf.EM_ARM,
	"arm64":   elf.EM_AARCH64,
	"loong64": elf.EM_LOONGARCH,
	"riscv64": elf.EM_RISCV,
}

type options struct {
	distDir string
	goos    string
	goarch  string
}

// packFile 是待写入包的一个文件。
type packFile struct {
	src  string
	mode int64
}

func main() {
	opts := options{
		distDir: "dist",
		goos:    envOr("GOOS_TARGET", "linux"),
		goarch:  envOr("GOARCH_TARGET", "amd64"),
	}
	var err error
	if args := os.Args[1:]; len(args) == 1 && args[0] == "registry" {
		// 插件源只发布 linux/amd64，不受 GOOS_TARGET / GOARCH_TARGET 影响。
		err = runRegistry(options{distDir: opts.distDir, goos: registryGOOS, goarch: registryGOARCH}, os.Stdout)
	} else {
		err = run(args, opts, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[pack] 失败:", err)
		os.Exit(1)
	}
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func run(args []string, opts options, out io.Writer) error {
	dirs, err := resolveDirs(args)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if err := packPlugin(dir, opts, out); err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
	}
	return writeChecksums(opts.distDir, out)
}

func resolveDirs(args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, errors.New("请指定插件目录，或使用 all")
	}
	var dirs []string
	for _, arg := range args {
		if arg != "all" {
			dirs = append(dirs, filepath.Clean(arg))
			continue
		}
		entries, err := os.ReadDir("plugins")
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join("plugins", e.Name()))
			}
		}
	}
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	if len(dirs) == 0 {
		return nil, errors.New("plugins/ 下没有插件")
	}
	return dirs, nil
}

func archiveFileName(m *pluginsdk.Manifest, goos, goarch string) string {
	return fmt.Sprintf("%s-%s-%s-%s.tar.gz", m.ID, m.Version, goos, goarch)
}

func packPlugin(dir string, opts options, out io.Writer) error {
	if _, ok := elfMachines[opts.goarch]; !ok || opts.goos != "linux" {
		return fmt.Errorf("不支持的目标平台 %s/%s", opts.goos, opts.goarch)
	}
	m, err := checkSource(dir)
	if err != nil {
		return fmt.Errorf("打包前检查: %w", err)
	}

	tmp, err := os.MkdirTemp("", "mp-pack-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	binPath := filepath.Join(tmp, "binary")
	if err := buildBinary(dir, m.Binary, binPath, opts); err != nil {
		return fmt.Errorf("构建: %w", err)
	}
	files, err := collectFiles(dir, m, binPath)
	if err != nil {
		return fmt.Errorf("收集文件: %w", err)
	}

	if err := os.MkdirAll(opts.distDir, 0o755); err != nil {
		return err
	}
	name := archiveFileName(m, opts.goos, opts.goarch)
	// 先写临时文件，自检通过后才改名，失败时不会在 dist/ 留下坏包。
	partial := filepath.Join(opts.distDir, name+".partial")
	defer os.Remove(partial)
	if err := writeArchive(partial, files); err != nil {
		return fmt.Errorf("写入产物: %w", err)
	}
	_, listing, err := verifyArchive(partial, name, opts.goos, opts.goarch)
	if err != nil {
		return fmt.Errorf("产物自检: %w", err)
	}
	if err := os.Rename(partial, filepath.Join(opts.distDir, name)); err != nil {
		return err
	}
	fmt.Fprintf(out, "[pack] %s 自检通过，包内文件：\n", name)
	for _, line := range listing {
		fmt.Fprintln(out, "  "+line)
	}
	return nil
}

// checkSource 读取 manifest 并在构建前拦截会导致安装后不可用的声明。
func checkSource(dir string) (*pluginsdk.Manifest, error) {
	if err := checkRegularFile(dir, manifestName); err != nil {
		return nil, err
	}
	m, err := pluginsdk.LoadManifestFile(filepath.Join(dir, manifestName))
	if err != nil {
		return nil, err
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if err := checkUI(m); err != nil {
		return nil, err
	}
	for _, ref := range referencedFiles(m) {
		if err := checkRegularFile(dir, ref); err != nil {
			return nil, fmt.Errorf("manifest 引用的文件: %w", err)
		}
		for d := path.Dir(ref); d != "."; d = path.Dir(d) {
			if isExcludedDir(d) {
				return nil, fmt.Errorf("manifest 引用的文件 %s 位于不打包的目录 %s", ref, d)
			}
		}
	}
	return m, nil
}

func checkUI(m *pluginsdk.Manifest) error {
	if m.DeclaresCustomUI() && !m.HasPermission(pluginsdk.PermUIESM) {
		return fmt.Errorf("声明了自定义 UI（mode=%s），但缺少 %s 权限", m.UI.Mode, pluginsdk.PermUIESM)
	}
	switch m.UI.Mode {
	case pluginsdk.RenderModeESM:
		if m.UI.ESMEntry == "" {
			return errors.New("ui.mode 为 esm 时 esm_entry 不能为空")
		}
	case pluginsdk.RenderModeHybrid:
		if m.UI.ESMEntry == "" && m.UI.IframeEntry == "" {
			return errors.New("ui.mode 为 hybrid 时 iframe_entry 与 esm_entry 至少填一个")
		}
	}
	return nil
}

// referencedFiles 返回 manifest 指向的包内相对路径（斜杠分隔，去重）。
func referencedFiles(m *pluginsdk.Manifest) []string {
	refs := []string{m.UI.IframeEntry, m.UI.ESMEntry, m.UI.ESMCSS}
	icon := strings.TrimSpace(m.Icon)
	if lower := strings.ToLower(icon); !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		refs = append(refs, icon)
	}
	var out []string
	for _, ref := range refs {
		if ref == "" {
			continue
		}
		if ref = path.Clean(ref); !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// checkRegularFile 要求 rel 是 dir 内存在、非空的普通文件，且路径各级都不是符号链接。
func checkRegularFile(dir, rel string) error {
	if !filepath.IsLocal(filepath.FromSlash(rel)) || strings.Contains(rel, `\`) {
		return fmt.Errorf("路径不安全: %q", rel)
	}
	parts := strings.Split(rel, "/")
	cur := dir
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return fmt.Errorf("%s 不可用: %w", rel, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s 不能经过符号链接", rel)
		}
		if i == len(parts)-1 && (!info.Mode().IsRegular() || info.Size() == 0) {
			return fmt.Errorf("%s 必须是非空普通文件", rel)
		}
	}
	return nil
}

// buildEnv 固定所有会改变产物的 Go 环境变量，使包哈希只取决于源码与 Go 版本。
// GOENV=off 用于忽略 go env -w 写入的设置：对那些设置，仅把环境变量置空并不能覆盖。
func buildEnv(opts options) []string {
	return []string{
		"GOENV=off",
		"GOFLAGS=",
		"GOEXPERIMENT=",
		"GOFIPS140=off",
		"GOWORK=off",
		"CGO_ENABLED=0",
		"GOOS=" + opts.goos,
		"GOARCH=" + opts.goarch,
		// 以下各项只对相应架构生效。
		"GO386=sse2",
		"GOAMD64=v1",
		"GOARM=7",
		"GOARM64=v8.0",
		"GORISCV64=rva20u64",
	}
}

func buildBinary(dir, binary, output string, opts options) error {
	pkgDir := filepath.Join(dir, "cmd", filepath.FromSlash(binary))
	if info, err := os.Stat(pkgDir); err != nil || !info.IsDir() {
		pkgDir = dir
	}
	// -buildvcs=false：不写入提交号与工作树状态，否则提交前后构建出的包哈希不同。
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", output, ".")
	cmd.Dir = pkgDir
	cmd.Env = append(os.Environ(), buildEnv(opts)...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}

// isExcludedDir 判断插件内的相对目录（斜杠分隔）是否不进包。
func isExcludedDir(rel string) bool {
	return rel == "ui/src" || slices.Contains([]string{"node_modules", ".vite", ".git"}, path.Base(rel))
}

func isJunk(name string) bool {
	return name == ".DS_Store" || strings.HasPrefix(name, "._")
}

// collectFiles 返回包内路径到源文件的映射。
func collectFiles(dir string, m *pluginsdk.Manifest, binPath string) (map[string]packFile, error) {
	files := map[string]packFile{}
	for _, sub := range []string{"ui", "assets", "bin"} {
		root := filepath.Join(dir, sub)
		if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		mode := int64(0o644)
		if sub == "bin" {
			mode = 0o755
		}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if isExcludedDir(rel) {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() && !isJunk(d.Name()) { // 符号链接等非普通文件一律跳过
				files[rel] = packFile{src: p, mode: mode}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	for _, ref := range referencedFiles(m) {
		if _, ok := files[ref]; !ok {
			files[ref] = packFile{src: filepath.Join(dir, filepath.FromSlash(ref)), mode: 0o644}
		}
	}
	files[manifestName] = packFile{src: filepath.Join(dir, manifestName), mode: 0o644}
	files[path.Clean(m.Binary)] = packFile{src: binPath, mode: 0o755}
	return files, nil
}

func writeArchive(dst string, files map[string]packFile) (err error) {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		data, err := os.ReadFile(files[name].src)
		if err != nil {
			return err
		}
		hdr := &tar.Header{
			Typeflag: tar.TypeReg,
			Name:     name,
			Mode:     files[name].mode,
			Size:     int64(len(data)),
			ModTime:  archiveTime,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// verifyArchive 只依据产物本身的内容做检查，wantName 是它最终的文件名。
// 返回包内 manifest 与文件清单。
func verifyArchive(archivePath, wantName, goos, goarch string) (*pluginsdk.Manifest, []string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, nil, err
	}

	type entry struct {
		mode int64
		data []byte
	}
	entries := map[string]entry{}
	var listing []string
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, nil, fmt.Errorf("包内含非普通文件: %s", hdr.Name)
		}
		if path.IsAbs(hdr.Name) || strings.Contains(hdr.Name, `\`) || slices.Contains(strings.Split(hdr.Name, "/"), "..") || path.Clean(hdr.Name) != hdr.Name {
			return nil, nil, fmt.Errorf("包内路径不安全: %s", hdr.Name)
		}
		if slices.ContainsFunc(strings.Split(hdr.Name, "/"), isJunk) {
			return nil, nil, fmt.Errorf("包内含系统垃圾文件: %s", hdr.Name)
		}
		if _, dup := entries[hdr.Name]; dup {
			return nil, nil, fmt.Errorf("包内路径重复: %s", hdr.Name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, nil, err
		}
		entries[hdr.Name] = entry{mode: hdr.Mode, data: data}
		listing = append(listing, fmt.Sprintf("%04o %10d  %s", hdr.Mode, len(data), hdr.Name))
	}
	if _, err := io.Copy(io.Discard, gz); err != nil { // 读完尾部以校验 gzip CRC
		return nil, nil, err
	}

	rawManifest, ok := entries[manifestName]
	if !ok {
		return nil, nil, errors.New("包内缺少 manifest.yaml")
	}
	m, err := pluginsdk.ParseManifest(rawManifest.data)
	if err != nil {
		return nil, nil, err
	}
	if got := archiveFileName(m, goos, goarch); got != wantName {
		return nil, nil, fmt.Errorf("包名 %s 与包内 manifest 不一致（应为 %s）", wantName, got)
	}

	bin, ok := entries[path.Clean(m.Binary)]
	if !ok {
		return nil, nil, fmt.Errorf("包内缺少二进制 %s", m.Binary)
	}
	if bin.mode&0o111 != 0o111 {
		return nil, nil, fmt.Errorf("二进制 %s 没有可执行位（%04o）", m.Binary, bin.mode)
	}
	ef, err := elf.NewFile(bytes.NewReader(bin.data))
	if err != nil {
		return nil, nil, fmt.Errorf("二进制 %s 不是有效 ELF: %w", m.Binary, err)
	}
	defer ef.Close()
	if want := elfMachines[goarch]; ef.Machine != want {
		return nil, nil, fmt.Errorf("二进制架构 %v 与目标 %s（%v）不符", ef.Machine, goarch, want)
	}

	for _, ref := range referencedFiles(m) {
		if e, ok := entries[ref]; !ok || len(e.data) == 0 {
			return nil, nil, fmt.Errorf("manifest 引用的 %s 在包内缺失或为空", ref)
		}
	}
	return m, listing, nil
}

// writeChecksums 为 dist/ 下现有的全部包生成 SHA256SUMS，并回读核对。
func writeChecksums(distDir string, out io.Writer) error {
	archives, err := filepath.Glob(filepath.Join(distDir, "*.tar.gz"))
	if err != nil {
		return err
	}
	var sb strings.Builder
	for _, p := range archives {
		sum, err := fileSHA256(p)
		if err != nil {
			return err
		}
		fmt.Fprintf(&sb, "%s  %s\n", sum, filepath.Base(p))
	}
	sumsPath := filepath.Join(distDir, "SHA256SUMS")
	if err := os.WriteFile(sumsPath, []byte(sb.String()), 0o644); err != nil {
		return err
	}

	raw, err := os.ReadFile(sumsPath)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != len(archives) {
		return fmt.Errorf("SHA256SUMS 行数 %d 与包数 %d 不符", len(lines), len(archives))
	}
	for _, line := range lines {
		want, name, ok := strings.Cut(line, "  ")
		if !ok {
			return fmt.Errorf("SHA256SUMS 格式错误: %q", line)
		}
		if got, err := fileSHA256(filepath.Join(distDir, name)); err != nil || got != want {
			return fmt.Errorf("SHA256SUMS 回读校验失败: %s（%v）", name, err)
		}
	}
	fmt.Fprintf(out, "[pack] SHA256SUMS 回读校验通过：\n%s", raw)
	return nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// runRegistry 先重新打包全部插件（避免误用 dist/ 中的旧包），再生成 registry.json 并回读自检。
func runRegistry(opts options, out io.Writer) error {
	updatedAt, err := headCommitTime()
	if err != nil {
		return err
	}
	published, err := os.ReadFile(registryFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := run([]string{"all"}, opts, out); err != nil {
		return err
	}
	distDir := opts.distDir
	dirs, err := resolveDirs([]string{"all"})
	if err != nil {
		return err
	}
	raw, err := buildRegistry(dirs, distDir, updatedAt)
	if err != nil {
		return err
	}
	if err := checkPublished(published, raw); err != nil {
		return err
	}
	if err := os.WriteFile(registryFile, raw, 0o644); err != nil {
		return err
	}
	written, err := os.ReadFile(registryFile)
	if err != nil {
		return err
	}
	if err := verifyRegistry(written, dirs, distDir); err != nil {
		return fmt.Errorf("%s 自检: %w", registryFile, err)
	}
	fmt.Fprintf(out, "[registry] %s 已生成并通过自检（%d 个插件，updated_at=%s）\n", registryFile, len(dirs), updatedAt)
	return nil
}

// checkPublished 以仓库现有的 registry.json 为已发布版本的依据，禁止同一版本的产物发生变化：
// 该版本的 Release 资产不会替换，索引中的摘要一旦改变，宿主下载后校验必然失败。
// published 为空表示首次生成。
func checkPublished(published, next []byte) error {
	if len(published) == 0 {
		return nil
	}
	var oldIndex, newIndex pluginsdk.RegistryIndex
	if err := json.Unmarshal(published, &oldIndex); err != nil {
		return fmt.Errorf("解析现有 %s: %w", registryFile, err)
	}
	if err := json.Unmarshal(next, &newIndex); err != nil {
		return err
	}
	for _, n := range newIndex.Plugins {
		for _, o := range oldIndex.Plugins {
			if o.ID != n.ID || o.Version != n.Version {
				continue
			}
			for platform, was := range o.Artifacts {
				if now := n.Artifacts[platform]; now.SHA256 != was.SHA256 || now.Size != was.Size {
					return fmt.Errorf("%s %s（%s）：该版本已发布，产物发生变化，请先升级版本号（已发布 sha256=%s size=%d，本次 sha256=%s size=%d）",
						n.ID, n.Version, platform, was.SHA256, was.Size, now.SHA256, now.Size)
				}
			}
		}
	}
	return nil
}

// headCommitTime 取 HEAD 的提交时间，使同一提交上重复生成的 registry.json 完全一致。
func headCommitTime() (string, error) {
	raw, err := exec.Command("git", "log", "-1", "--format=%cI").Output()
	if err != nil {
		return "", fmt.Errorf("读取 HEAD 提交时间: %w", err)
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(raw)))
	if err != nil {
		return "", err
	}
	return t.UTC().Format(time.RFC3339), nil
}

func buildRegistry(dirs []string, distDir, updatedAt string) ([]byte, error) {
	index := pluginsdk.RegistryIndex{
		SchemaVersion: pluginsdk.RegistrySchemaVersion,
		Name:          registryName,
		UpdatedAt:     updatedAt,
	}
	for _, dir := range dirs {
		m, err := checkSource(dir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		artifact, err := registryArtifact(m, distDir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		index.Plugins = append(index.Plugins, registryEntry(m, artifact))
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(index); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// registryArtifact 读取 dist/ 中与 manifest 对应的包；包内 manifest 与源码不同说明包已过期。
func registryArtifact(m *pluginsdk.Manifest, distDir string) (pluginsdk.RegistryArtifact, error) {
	var none pluginsdk.RegistryArtifact
	name := archiveFileName(m, registryGOOS, registryGOARCH)
	p := filepath.Join(distDir, name)
	packed, _, err := verifyArchive(p, name, registryGOOS, registryGOARCH)
	if err != nil {
		return none, err
	}
	if !reflect.DeepEqual(packed, m) {
		return none, fmt.Errorf("%s 内的 manifest 与源码不一致，请重新打包", name)
	}
	sum, err := fileSHA256(p)
	if err != nil {
		return none, err
	}
	info, err := os.Stat(p)
	if err != nil {
		return none, err
	}
	return pluginsdk.RegistryArtifact{
		URL:    fmt.Sprintf("%s/%s-v%s/%s", releaseBase, m.ID, m.Version, name),
		SHA256: sum,
		Size:   info.Size(),
	}, nil
}

func registryEntry(m *pluginsdk.Manifest, artifact pluginsdk.RegistryArtifact) pluginsdk.RegistryPlugin {
	return pluginsdk.RegistryPlugin{
		ID:             m.ID,
		Name:           m.Name,
		Version:        m.Version,
		APIVersion:     m.APIVersion,
		Runtime:        m.Runtime,
		Description:    m.Description,
		Author:         m.Author,
		AuthorURL:      m.AuthorURL,
		Icon:           m.Icon,
		Label:          m.Label,
		MinCoreVersion: m.MinCoreVersion,
		MaxCoreVersion: m.MaxCoreVersion,
		Permissions:    m.Permissions,
		Hooks:          m.Hooks,
		Requires:       m.Requires,
		Artifacts:      map[string]pluginsdk.RegistryArtifact{registryGOOS + "/" + registryGOARCH: artifact},
	}
}

// verifyRegistry 按 SDK 的结构严格解析 raw，并逐条与源码 manifest 及 dist/ 中的包核对。
// SDK 没有提供 registry 校验函数，因此这里自行比较。
func verifyRegistry(raw []byte, dirs []string, distDir string) error {
	var index pluginsdk.RegistryIndex
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&index); err != nil {
		return err
	}
	if index.SchemaVersion != pluginsdk.RegistrySchemaVersion {
		return fmt.Errorf("schema_version = %d", index.SchemaVersion)
	}
	if _, err := time.Parse(time.RFC3339, index.UpdatedAt); err != nil {
		return fmt.Errorf("updated_at: %w", err)
	}
	if len(index.Plugins) != len(dirs) {
		return fmt.Errorf("插件数 %d 与源码目录数 %d 不符", len(index.Plugins), len(dirs))
	}
	seen := map[string]bool{}
	for i, dir := range dirs {
		got := index.Plugins[i]
		if seen[got.ID] {
			return fmt.Errorf("插件 ID 重复: %s", got.ID)
		}
		seen[got.ID] = true
		m, err := checkSource(dir)
		if err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		if got.ID != m.ID || got.Version != m.Version {
			return fmt.Errorf("%s@%s 与 manifest %s@%s 不符", got.ID, got.Version, m.ID, m.Version)
		}
		want, err := registryArtifact(m, distDir)
		if err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		if a := got.Artifacts[registryGOOS+"/"+registryGOARCH]; len(got.Artifacts) != 1 || a != want {
			return fmt.Errorf("%s 的 artifacts 与 dist/ 中的包不符: %+v", got.ID, got.Artifacts)
		}
	}
	return nil
}
