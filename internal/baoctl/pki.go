package baoctl

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

const maxCSRSize = 256 << 10

var (
	pkiPathSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	pkiUsername    = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,128}$`)
)

type signRequest struct {
	CSR string `json:"csr"`
	TTL string `json:"ttl,omitempty"`
}

type signResponse struct {
	LeaseID       string `json:"lease_id,omitempty"`
	LeaseDuration int    `json:"lease_duration,omitempty"`
	Data          struct {
		Certificate  string   `json:"certificate"`
		IssuingCA    string   `json:"issuing_ca,omitempty"`
		Chain        []string `json:"ca_chain,omitempty"`
		SerialNumber string   `json:"serial_number,omitempty"`
		NotBefore    int64    `json:"not_before,omitempty"`
		Expiration   int64    `json:"expiration,omitempty"`
	} `json:"data"`
}

func runPKISign(ctx context.Context, args []string, out, errOut io.Writer) error {
	f := flags("pki sign", out)
	address := f.String("address", "", "OpenBao HTTPS 地址")
	username := f.String("username", "", "OpenBao Userpass 用户名")
	authMount := f.String("auth-mount", "userpass", "Userpass 挂载路径")
	mount := f.String("mount", "pki", "PKI 挂载路径")
	role := f.String("role", "", "签发角色")
	cel := f.Bool("cel", false, "使用 CEL 签发角色")
	csrFile := f.String("csr", "", "已有的 PEM CSR 文件")
	ttl := f.String("ttl", "", "请求的证书有效期")
	caFile := f.String("ca-cert", "", "OpenBao HTTPS 信任 CA PEM 文件")
	format := f.String("format", "pem", "输出格式 pem 或 json")
	if err := parse(f, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || (*format != "pem" && *format != "json") {
		return errors.New("pki sign 参数无效，运行 baoctl pki sign --help 查看用法")
	}
	if !pkiUsername.MatchString(*username) || *username == "." || *username == ".." {
		return errors.New("请用 --username 指定有效的 OpenBao 用户名")
	}
	if !pkiPathSegment.MatchString(*role) {
		return errors.New("请用 --role 指定有效的 PKI 签发角色")
	}
	for _, mountPath := range []string{*authMount, *mount} {
		for _, segment := range strings.Split(mountPath, "/") {
			if !pkiPathSegment.MatchString(segment) {
				return errors.New("--auth-mount 和 --mount 必须使用相对挂载路径")
			}
		}
	}
	if *csrFile == "" {
		return errors.New("请用 --csr 指定已有的 PEM CSR 文件")
	}
	csr, err := readLimitedFile(*csrFile, maxCSRSize)
	if err != nil {
		return fmt.Errorf("读取 CSR 失败 %w", err)
	}
	if !isSinglePEM(csr, "CERTIFICATE REQUEST") && !isSinglePEM(csr, "NEW CERTIFICATE REQUEST") {
		return errors.New("--csr 文件必须只包含一份 PEM 编码的 CSR")
	}
	var roots *x509.CertPool
	if *caFile != "" {
		ca, err := readLimitedFile(*caFile, maxResponse)
		if err != nil {
			return fmt.Errorf("读取 OpenBao HTTPS CA 文件失败 %w", err)
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(ca) {
			return errors.New("--ca-cert 文件未包含有效的 PEM CA 证书")
		}
	}
	c, err := newClient(*address, roots)
	if err != nil {
		return err
	}
	defer c.http.CloseIdleConnections()
	t, err := openTerminal(ctx)
	if err != nil {
		return err
	}
	password, err := t.password(ctx, "OpenBao 用户密码")
	t.close()
	if err != nil {
		return err
	}
	auth, err := c.userpassLogin(ctx, *authMount, *username, password)
	password = ""
	if err != nil {
		return fmt.Errorf("OpenBao 用户登录失败 (%w)", err)
	}
	path := *mount + "/sign/" + *role
	if *cel {
		path = *mount + "/cel/sign/" + *role
	}
	return c.signCSR(ctx, auth, path, signRequest{CSR: string(csr), TTL: *ttl}, *format, out, errOut)
}

func (c *Client) signCSR(ctx context.Context, auth authResponse, path string, request signRequest, format string, out, errOut io.Writer) error {
	var response signResponse
	err := c.call(ctx, "POST", path, auth.Auth.Token, request, false, &response)
	// Revoking a token can also revoke certificates issued with a lease.
	// Leave ambiguous results to server-side expiration as well.
	rejected := isStatus(err, 400) || isStatus(err, 403) || isStatus(err, 404)
	if auth.Auth.Type != "batch" && (rejected || (err == nil && response.LeaseID == "")) {
		defer func() {
			if err := c.revoke(auth.Auth.Token); err != nil {
				fmt.Fprintf(errOut, "警告：OpenBao 临时登录令牌撤销失败 (%v)\n", err)
			}
		}()
	}
	if err != nil {
		return fmt.Errorf("OpenBao CSR 签发请求失败 (%w)", err)
	}
	if response.LeaseID != "" {
		fmt.Fprintln(errOut, "警告：OpenBao 签发了带租约的证书，登录令牌失效可能导致证书被吊销")
	}
	certificate := strings.TrimSpace(response.Data.Certificate)
	if !isSinglePEM([]byte(certificate), "CERTIFICATE") {
		return errors.New("OpenBao 签发响应未包含有效的 PEM 叶证书")
	}
	if format == "pem" {
		_, err := fmt.Fprintln(out, certificate)
		return err
	}
	if response.Data.IssuingCA != "" && !isSinglePEM([]byte(response.Data.IssuingCA), "CERTIFICATE") {
		return errors.New("OpenBao 签发响应包含无效的签发 CA PEM")
	}
	for _, cert := range response.Data.Chain {
		if !isSinglePEM([]byte(cert), "CERTIFICATE") {
			return errors.New("OpenBao 签发响应包含无效的 CA 证书链 PEM")
		}
	}
	return json.NewEncoder(out).Encode(response)
}

func isSinglePEM(data []byte, blockType string) bool {
	data = bytes.TrimSpace(data)
	if !bytes.HasPrefix(data, []byte("-----BEGIN "+blockType+"-----")) || bytes.Count(data, []byte("-----BEGIN ")) != 1 {
		return false
	}
	block, rest := pem.Decode(data)
	return block != nil && block.Type == blockType && len(block.Headers) == 0 && len(block.Bytes) > 0 && len(bytes.TrimSpace(rest)) == 0
}

func readLimitedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("文件超过 %d 字节限制", limit)
	}
	return data, nil
}
