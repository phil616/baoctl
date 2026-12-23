package baoctl

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
)

// Release builds set Version from the tag using the Go linker's -X flag.
var Version = "0.4.0"

const usage = `baoctl — OpenBao 配置同步与证书签发（Linux / Windows amd64）

用法：baoctl [--state-dir DIR] <命令>

  init [--address URL] [--machine NAME] [--apps app1,app2]
       [--username admin] [--output-dir DIR]
       [--classified prod|test|dev] [--typename apps|files]
       交互初始化机器身份或恢复接入；应用可留空，--apps 可选
  app add <APP> [--classified prod|test|dev] [--typename apps|files] [--username admin]
       交互授权本机读取一个现有目标，保留已有授权
  sync <APP> [--classified prod|test|dev] [--typename apps|files] [--expect-version N]
       自动认证、拉取最新 KV v2 配置、原子生成文件；失败返回非零
  status
       仅查看本地登记及文件状态，不证明配置是最新版本
  doctor
       检查连接、机器认证、所有登记目标读取及格式，不写文件
  pki sign --address URL --username USER --role ROLE --csr FILE
       [--auth-mount userpass] [--mount pki] [--cel] [--ttl 720h]
       [--ca-cert FILE] [--format pem|json]
       登录 OpenBao 用户并提交现有 PEM CSR；标准输出为叶证书或含证书链的 JSON
  version

OpenBao 密码仅从终端隐藏输入。pki sign 无需 init 或本机提权。
配置同步相关命令需 root 或提升的 Windows 管理员权限。KV 路径：kv/<classified>/<typename>/<APP>/env，默认 prod/apps。
apps 输出：<输出目录>/<APP>.env[.test|.development]，prod 无后缀。
files 输出：<输出目录>/<APP>/<classified>/<FILENAME>，解码并校验 SHA256。
输出文件仅供特权身份访问。分类参数需在 app add 与 sync 时一致指定。
`

func flags(name string, w io.Writer) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	// flag's default errors echo unknown arguments, which may contain secrets.
	f.SetOutput(io.Discard)
	f.Usage = func() { fmt.Fprint(w, usage) }
	return f
}
func parse(f *flag.FlagSet, args []string) error {
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errors.New("命令参数无效，运行 baoctl help 查看用法")
	}
	return nil
}

func Run(ctx context.Context, args []string, out, errOut io.Writer) error {
	global := flags("baoctl", out)
	dir := global.String("state-dir", "", "私有状态目录")
	if err := parse(global, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	args = global.Args()
	if len(args) == 0 || args[0] == "help" {
		fmt.Fprint(out, usage)
		return nil
	}
	if args[0] == "version" {
		fmt.Fprintln(out, Version)
		return nil
	}
	if args[0] == "pki" {
		if len(args) == 2 && (args[1] == "-h" || args[1] == "--help") {
			fmt.Fprint(out, usage)
			return nil
		}
		if len(args) < 2 || args[1] != "sign" {
			return errors.New("用法：baoctl pki sign --address URL --username USER --role ROLE --csr FILE")
		}
		return runPKISign(ctx, args[2:], out, errOut)
	}
	if !slices.Contains([]string{"init", "app", "sync", "status", "doctor"}, args[0]) {
		return errors.New("未知命令，运行 baoctl help 查看用法")
	}
	if err := requireAdmin(); err != nil {
		return err
	}
	if *dir == "" {
		state, _, err := defaultDirs()
		if err != nil {
			return err
		}
		*dir = state
	}
	// Do not create state directories for read-only commands on uninitialized hosts.
	if args[0] != "init" {
		if err := secureDir(*dir, false); err != nil {
			return errors.New("本机状态目录不可用，请先运行 init 或检查目录权限")
		}
	}
	lock, err := lockState(*dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	switch args[0] {
	case "init":
		return initialize(ctx, *dir, args[1:], out)
	case "app":
		if len(args) < 3 || args[1] != "add" {
			return errors.New("用法：baoctl app add <APP> [--username admin]")
		}
		if err := validName(args[2]); err != nil {
			return err
		}
		f := flags("app add", out)
		target := targetFlags(f, args[2])
		username := f.String("username", "admin", "管理员用户名")
		if err := parse(f, args[3:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if f.NArg() != 0 {
			return errors.New("app add 含多余参数")
		}
		if err := target.validate(); err != nil {
			return err
		}
		s, err := loadState(*dir)
		if err != nil {
			return err
		}
		if !s.Ready {
			return errors.New("存在未完成接入，请先运行 init 恢复")
		}
		return withAdmin(ctx, s, *username, out, func(c *Client, token string) error {
			if !slices.Contains(s.Targets, *target) {
				// Validate before saving intent to avoid pending state on simple typos.
				kv, err := c.readKV(ctx, token, *target)
				if err != nil {
					return err
				}
				if _, _, err = target.render(kv.Data.Data); err != nil {
					return err
				}
				s.Targets = append(s.Targets, *target)
				sortTargets(s.Targets)
				s.Ready = false
				if err := saveState(*dir, s); err != nil {
					return err
				}
			}
			if err := reconcile(ctx, c, token, *dir, s); err != nil {
				return err
			}
			fmt.Fprintf(out, "目标 %s 已授权；运行 baoctl sync %s --classified %s --typename %s 生成文件\n", target, target.Name, target.Classified, target.Typename)
			return nil
		})
	case "sync":
		if len(args) < 2 {
			return errors.New("用法：baoctl sync <APP> [--expect-version N]")
		}
		if err := validName(args[1]); err != nil {
			return err
		}
		f := flags("sync", out)
		target := targetFlags(f, args[1])
		version := f.Int("expect-version", 0, "要求当前 KV 版本")
		if err := parse(f, args[2:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if err := target.validate(); err != nil {
			return err
		}
		if f.NArg() != 0 || *version < 0 {
			return errors.New("sync 参数无效")
		}
		s, err := loadState(*dir)
		if err != nil {
			return err
		}
		c, err := NewClient(s.Address)
		if err != nil {
			return err
		}
		return syncTarget(ctx, c, s, *target, *version, out)
	case "status", "doctor":
		if len(args) != 1 {
			return errors.New("status/doctor 不接受额外参数")
		}
		s, err := loadState(*dir)
		if err != nil {
			return err
		}
		if args[0] == "status" {
			return status(s, out)
		}
		c, err := NewClient(s.Address)
		if err != nil {
			return err
		}
		return doctor(ctx, c, s, out)
	}
	return errors.New("未实现的命令")
}

func (t *terminal) line(label, fallback string) (string, error) {
	if fallback != "" {
		fmt.Fprintf(t.f, "%s [%s]: ", label, fallback)
	} else {
		fmt.Fprintf(t.f, "%s: ", label)
	}
	type lineResult struct {
		line string
		err  error
	}
	ch := make(chan lineResult, 1)
	go func() { line, err := t.reader.ReadString('\n'); ch <- lineResult{line, err} }()
	var line string
	var err error
	select {
	case <-t.ctx.Done():
		return "", errors.New("终端输入已取消")
	case r := <-ch:
		line, err = r.line, r.err
	}
	if err != nil {
		return "", errors.New("终端输入中断")
	}
	line = strings.TrimSpace(line)
	if line == "" {
		line = fallback
	}
	return line, nil
}
func initialize(ctx context.Context, dir string, args []string, out io.Writer) error {
	f := flags("init", out)
	classification := targetFlags(f, "init")
	address := f.String("address", "", "Server HTTPS 地址")
	machine := f.String("machine", "", "机器名称")
	apps := f.String("apps", "", "可选的逗号分隔应用名；留空仅初始化机器")
	username := f.String("username", "admin", "管理员用户名")
	output := f.String("output-dir", "", "文件输出目录")
	if err := parse(f, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New("init 含多余参数")
	}
	if err := classification.validate(); err != nil {
		return err
	}
	appsProvided := false
	classificationProvided := false
	f.Visit(func(f *flag.Flag) {
		if f.Name == "classified" || f.Name == "typename" {
			classificationProvided = true
		}
		if f.Name == "apps" {
			appsProvided = true
		}
	})
	s, err := loadState(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	newState := s == nil
	if s != nil {
		if *address != "" || *machine != "" || appsProvided || classificationProvided || *output != "" {
			return errors.New("本机已登记；恢复请直接运行 init，新增应用请用 app add")
		}
		fmt.Fprintf(out, "核对/恢复本机 %s，身份 %s\n", s.Machine, s.role())
	} else {
		t, err := openTerminal(ctx)
		if err != nil {
			return err
		}
		defer t.close()
		if *address == "" {
			*address, err = t.line("OpenBao 地址", "https://openbao.example.com")
			if err != nil {
				return err
			}
		}
		if *machine == "" {
			hostname, _ := os.Hostname()
			*machine, err = t.line("机器名称", strings.ToLower(hostname))
			if err != nil {
				return err
			}
		}
		if !appsProvided {
			*apps, err = t.line("本机应用（可留空；多个用逗号分隔，填写时需已在 Web UI 创建）", "")
			if err != nil {
				return err
			}
		}
		if *output == "" {
			_, *output, err = defaultDirs()
			if err != nil {
				return err
			}
		}
		var id [8]byte
		if _, err = rand.Read(id[:]); err != nil {
			return errors.New("生成机器标识失败")
		}
		s = &State{Schema: 2, Address: strings.TrimRight(*address, "/"), Machine: *machine, ID: hex.EncodeToString(id[:]), OutputDir: *output}
		var names []string
		names, err = parseApps(*apps)
		for _, name := range names {
			target := *classification
			target.Name = name
			s.Targets = append(s.Targets, target)
		}
		if err != nil {
			return err
		}
		if err := s.validate(); err != nil {
			return err
		}
		if err := secureDir(s.OutputDir, true); err != nil {
			return err
		}
		if len(s.Targets) == 0 {
			fmt.Fprintf(t.f, "将初始化本机 %s 的机器身份，暂不授予任何应用读取权限。\n", s.Machine)
		} else {
			fmt.Fprintf(t.f, "将接入本机 %s，为 %s 创建只读身份；不操作现有 Agent。\n", s.Machine, strings.Join(names, ", "))
		}
		yes, err := t.line("继续？输入 yes", "")
		if err != nil {
			return err
		}
		if yes != "yes" {
			return errors.New("操作已取消")
		}
	}
	return withAdmin(ctx, s, *username, out, func(c *Client, token string) error {
		if newState {
			// Do not pin a typo or an inaccessible Server into local state.
			for _, app := range s.Targets {
				kv, err := c.readKV(ctx, token, app)
				if err != nil {
					return fmt.Errorf("目标 %s 预检失败: %w", app, err)
				}
				if _, _, err := app.render(kv.Data.Data); err != nil {
					return err
				}
			}
			if err := saveState(dir, s); err != nil {
				return err
			}
		}
		if err := reconcile(ctx, c, token, dir, s); err != nil {
			return fmt.Errorf("接入未完成；修复原因后运行 baoctl init 恢复: %w", err)
		}
		if len(s.Targets) == 0 {
			fmt.Fprintln(out, "本机身份已初始化并验证，尚未登记应用。创建应用 KV 后，用 baoctl app add <APP> 授权。")
		} else {
			fmt.Fprintln(out, "本机身份与所有登记目标读取权限已验证。用 baoctl sync <APP> 并指定相同分类参数生成文件。")
		}
		return nil
	})
}

func parseApps(raw string) ([]string, error) {
	apps := []string{}
	if strings.TrimSpace(raw) == "" {
		return apps, nil
	}
	seen := map[string]bool{}
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if err := validName(name); err != nil {
			return nil, err
		}
		if seen[name] {
			return nil, errors.New("应用列表重复")
		}
		seen[name] = true
		apps = append(apps, name)
	}
	slices.Sort(apps)
	return apps, nil
}

func withAdmin(ctx context.Context, s *State, username string, out io.Writer, fn func(*Client, string) error) (result error) {
	if ok, _ := regexp.MatchString(`^[A-Za-z0-9_.@-]{1,128}$`, username); !ok {
		return errors.New("管理员用户名格式无效")
	}
	t, err := openTerminal(ctx)
	if err != nil {
		return err
	}
	defer t.close()
	var password string
	username, err = t.line("管理员用户名", username)
	if err != nil {
		return err
	}
	if ok, _ := regexp.MatchString(`^[A-Za-z0-9_.@-]{1,128}$`, username); !ok {
		return errors.New("管理员用户名格式无效")
	}
	c, err := NewClient(s.Address)
	if err != nil {
		return err
	}
	if err := c.health(ctx); err != nil {
		return err
	}
	password, err = t.password(ctx, "管理员密码")
	if err != nil {
		return err
	}
	r, err := c.userpassLogin(ctx, "userpass", username, password)
	password = ""
	if err != nil {
		return err
	}
	defer func() {
		if err := c.revoke(r.Auth.Token); err != nil {
			result = errors.Join(result, fmt.Errorf("临时管理员会话撤销失败，请在可信终端检查会话；密码未保存: %w", err))
		}
	}()
	return fn(c, r.Auth.Token)
}

func status(s *State, out io.Writer) error {
	fmt.Fprintf(out, "机器：%s\nServer：%s\n身份：%s\n接入完成：%t\n", s.Machine, s.Address, s.role(), s.Ready)
	if len(s.Targets) == 0 {
		fmt.Fprintln(out, "尚未登记应用；创建应用 KV 后，用 baoctl app add <APP> 授权。")
	}
	for _, app := range s.Targets {
		paths, err := localOutputPaths(s.OutputDir, app)
		if err != nil || len(paths) == 0 {
			fmt.Fprintf(out, "%s：文件不存在或目录权限异常\n", app)
			continue
		}
		for _, path := range paths {
			if err := checkFile(path); err != nil {
				fmt.Fprintf(out, "%s：文件不存在或权限异常\n", app)
				continue
			}
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "%s：文件存在，写入时间 %s，%s\n", app, info.ModTime().Format("2006-01-02T15:04:05Z07:00"), path)
		}
	}
	fmt.Fprintln(out, "本地文件存在不代表最新配置；发布前必须成功执行 sync。")
	return nil
}

func doctor(ctx context.Context, c *Client, s *State, out io.Writer) (result error) {
	if !s.Ready {
		return errors.New("接入未完成，请运行 init 恢复")
	}
	if err := c.health(ctx); err != nil {
		return err
	}
	fmt.Fprintln(out, "Server：可达，已初始化且未封印")
	if len(s.Targets) > 0 {
		if err := secureDir(s.OutputDir, false); err != nil {
			return errors.New("输出目录缺失或权限异常；重启后请先运行 sync 生成运行时目录")
		}
	}
	token, err := c.machineLogin(ctx, s)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, c.revoke(token)) }()
	fmt.Fprintln(out, "机器认证：通过，Token 策略与有效期符合预期")
	if len(s.Targets) == 0 {
		fmt.Fprintln(out, "尚未登记应用；未执行应用配置检查。")
	}
	for _, app := range s.Targets {
		kv, err := c.readKV(ctx, token, app)
		if err != nil {
			return fmt.Errorf("目标 %s: %w", app, err)
		}
		if _, _, err := app.render(kv.Data.Data); err != nil {
			return fmt.Errorf("目标 %s: %w", app, err)
		}
		fmt.Fprintf(out, "%s：读取及格式通过，KV 版本 %d\n", app, kv.Data.Metadata.Version)
	}
	fmt.Fprintln(out, "未修改输出文件，也未检查 Docker 业务健康。")
	return nil
}
