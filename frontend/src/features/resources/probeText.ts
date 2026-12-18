// “测试连接”失败时给人看的说明：后端返回 code（哪一种原因），这里换成当前界面语言的一句话和怎么办。
// 不认识的 code 退回后端的中文原话（tb 能翻的会翻）。

import type { ProbeProblem } from '../../api/types'
import { t, tb } from '../../shared/i18n'

interface Where {
  address?: string
  port?: number
  user?: string
}

/** 服务器（SSH）测试连接的失败原因 */
export function probeProblemText(p: ProbeProblem, where: Where): { message: string; hint: string } {
  const address = where.address || ''
  const port = where.port || 22
  const user = where.user || 'simpleops_ro'
  switch (p.code) {
    case 'dns':
      return { message: t('找不到主机名 {address}', { address }), hint: t('检查地址有没有写错；用 IP 地址也可以。') }
    case 'refused':
      return { message: t('连得到这台机器，但 {port} 端口没有 SSH 服务', { port }), hint: t('确认 sshd 在运行（systemctl status sshd），端口有没有填对。') }
    case 'unreachable':
      return { message: t('网络不通，到不了 {address}', { address }), hint: t('检查地址，以及 Agent 这台服务器和它之间的网络、路由。') }
    case 'timeout':
      return { message: t('连接 {address}:{port} 超时', { address, port }), hint: t('地址不对、机器没开，或者防火墙挡住了这个端口。') }
    case 'credential_missing':
      return { message: t('钥匙文件读不到了'), hint: t('重新生成一把钥匙，或者重新上传私钥。') }
    case 'key_unparsable':
      return { message: t('这把私钥读不了'), hint: t('私钥不能带密码短语；也可以让 Agent 生成一把新的。') }
    case 'host_key_changed':
      return { message: t('主机指纹和刚才核对的不一样'), hint: t('机器可能刚重装过，或者地址指向了别的机器。重新点“测试连接”核对指纹。') }
    case 'auth':
      return { message: t('SSH 登录被拒绝：账号 {user} 还没建好，或者公钥还没加进去', { user }), hint: t('在那台机器上用 root 运行上面那条命令，然后再测一次。') }
    case 'ssh_closed':
      return { message: t('SSH 服务没让登录就断开了'), hint: t('可能是 sshd 限制了账号或来源地址（AllowUsers、AllowGroups、hosts.deny），或者这个端口上不是 SSH。') }
    case 'not_ssh':
      return { message: t('这个端口上好像不是 SSH 服务'), hint: t('确认端口号；SSH 默认是 22。') }
    case 'policy':
      return { message: t('命令被只读规则拦下了'), hint: '' }
    default:
      return { message: tb(p.message) || t('连接失败'), hint: tb(p.hint ?? '') }
  }
}

/** Prometheus 测试连接的失败原因 */
export function promProblemText(p: ProbeProblem): { message: string; hint: string } {
  switch (p.code) {
    case 'credential':
      return { message: t('账号的凭据读不到'), hint: t('重新填一次密码或令牌。') }
    case 'auth':
      return { message: t('地址对了，但账号或令牌不对'), hint: t('检查认证方式和凭据。') }
    case 'not_found':
      return { message: t('这个地址上没有 Prometheus 的查询接口'), hint: t('地址只填到端口（例如 http://127.0.0.1:9090），后面不用加 /graph；有前缀的话带上前缀。') }
    case 'not_prometheus':
      return { message: t('这个地址返回的不是 Prometheus 的数据'), hint: t('确认地址指向 Prometheus，而不是 Grafana 或别的网页。') }
    case 'refused':
      return { message: t('连得到这台机器，但端口上没有服务'), hint: t('确认 Prometheus 在运行、端口填对了（默认 9090）。') }
    case 'dns':
      return { message: t('找不到这个主机名'), hint: t('检查地址有没有写错。') }
    case 'timeout':
      return { message: t('连接超时'), hint: t('地址不对，或者防火墙挡住了。') }
    case 'tls':
      return { message: t('HTTPS 证书校验没通过'), hint: t('证书是自签的话，请改用内网的 http 地址，或者让管理员换成受信任的证书。') }
    default:
      return { message: tb(p.message) || t('连不上 Prometheus'), hint: tb(p.hint ?? '') }
  }
}

/** Prometheus、日志来源“试打开链接”生成不了的原因 */
export function linkProblemText(p: ProbeProblem): string {
  switch (p.code) {
    case 'template':
      return t('link_template 写得不对：{detail}', { detail: tb(p.detail ?? '') })
    case 'grafana_missing':
      return t('grafana_link 指向的 Grafana（{id}）在这个环境里还没登记，证据不会带查看链接', { id: p.detail ?? '' })
    case 'none':
      return t('没有填 link_template，也没有 grafana_link，证据不会带查看链接')
    default:
      return tb(p.message)
  }
}
