# 用 OpenBao 签发证书

`baoctl pki sign` 在终端隐藏输入 OpenBao Userpass 用户的密码，将已有的 PEM CSR 提交给服务端角色，并把证书写到标准输出。Linux 普通用户可直接执行，包括 WSL。签发过程独立于机器初始化和 AppRole，不生成或保存私钥与 CSR，也不持久化登录令牌。

## 服务端准备

由 OpenBao 管理员配置 Userpass 登录、PKI 签发者和角色。给签发用户授予对应路径的 `update` 权限即可提交 CSR。常规角色用 `pki/sign/web`，CEL 角色用 `pki/cel/sign/web`，ACL 中的路径应与实际挂载名和角色名一致。[Userpass API](https://openbao.org/docs/api/auth/userpass/#login) · [PKI 签发 API](https://openbao.org/docs/api/secret/pki/#sign-certificate) · [CEL 签发 API](https://openbao.org/docs/api/secret/pki/#sign-certificate-against-cel-role)

例如给 `team-pki` 下的一个 CEL 角色授权，并允许用户结束自己的会话。如果账号已有 OpenBao 的 `default` 策略，其中通常已包含 `auth/token/revoke-self`。

```hcl
path "team-pki/cel/sign/approved-https" {
  capabilities = ["update"]
}

path "auth/token/revoke-self" {
  capabilities = ["update"]
}
```

常规角色应配置为使用 CSR 中的 CN 和 SAN。CEL 角色应从 CSR 读取获准的身份，并按策略处理请求有效期。常规用户证书宜使用不生成租约的角色。带租约的证书可能随登录令牌失效而被吊销，baoctl 会提示并让令牌按服务端配置到期。无租约的正常签发结束后，baoctl 尝试撤销 Service Token。[角色配置](https://openbao.org/docs/api/secret/pki/#createupdate-role) · [撤销当前 Token](https://openbao.org/docs/api/auth/token/#revoke-a-token-self)

## 提交现有 CSR

下例使用自定义 Userpass 挂载和 CEL 角色。将地址、挂载、账号和角色替换成实际部署值。签发成功后才将叶证书写入 `server.pem`。

```bash
certificate=$(baoctl pki sign \
  --address https://openbao.example.com \
  --ca-cert ./openbao-management-ca.pem \
  --auth-mount pki-operators --username https-operator \
  --mount team-pki --cel --role approved-https \
  --csr ./server.csr --ttl 720h) && printf '%s\n' "$certificate" > server.pem
```

- `--csr` 接收一份外部准备的 PEM CSR，最大 256 KiB。OpenBao 检查 CSR 和签发策略。
- Userpass 和 PKI 默认分别挂载在 `userpass` 和 `pki`。使用常规角色时省略 `--cel`。
- `--ttl` 会交给服务端，最终有效期由角色和签发者决定。省略时由服务端决定是否允许签发及采用何种有效期。
- `--ca-cert` 指定验证 OpenBao **HTTPS 管理端**的 CA PEM。省略时使用系统信任库。业务证书的 CA 链由所选签发角色返回。

需要叶证书、签发 CA 和证书链时，在同一次签发命令中加 `--format json` 并保存输出。JSON 的 `data.certificate` 是叶证书，`data.issuing_ca` 是签发 CA，`data.ca_chain` 是服务端返回的 CA 链，可能包含根证书。响应中的 `data.serial_number`、`data.not_before` 和 `data.expiration` 可用于登记。部署前在外部核对证书与 CSR 的公钥、SAN、用途和证书链。[参考项目签发流程](https://github.com/phil616/altasci-pqc-lab/blob/main/OPERATIONS.md#签发和交付证书)

登录失败请核对 `--auth-mount` 和账号。签发收到 `403` 时核对该账号对签发路径的权限，收到 `400` 时核对 CSR、角色约束和有效期。若签发请求超时或响应丢失，先去 OpenBao 核对签发记录，再决定是否重试。

实例：
若原始签发为：
```
bao write -format=json
altasci-pqc-mtls-v3/cel/sign/approved-mtls-server
csr=@mtls-server.csr ttl=168h > mtls-server-response.json
```
则对应baoctl为
```
baoctl pki sign \
  --address https://secret.altasci.com \
  --auth-mount altasci-pqc-ops-v3 \
  --username pki-mtls-operator \
  --mount altasci-pqc-mtls-v3 \
  --cel --role approved-mtls-client \
  --csr ./mtls-client.csr \
  --ttl 168h \
  --format json > mtls-client-response.json
```