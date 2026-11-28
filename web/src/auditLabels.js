// 审计操作的中文可视化：把后端的 `ai.task`、`rounds:3 tools:4` 这类技术标识
// 翻译成人类可读的中文，同时保留原始值供悬停查看 / 副行显示。

// 操作名 → { label: 中文, icon: 分类关键字 }
const ACTION_LABELS = {
  // AI 助手
  'ai.chat': 'AI 问答',
  'ai.task': 'AI 自动任务',
  'ai.command': 'AI 执行命令',
  'ai.command.blocked': 'AI 命令被拦截',
  'ai.command.confirm': 'AI 命令已确认',
  'ai.file.replace': 'AI 替换文件内容',
  'ai.file.write': 'AI 写入文件',
  'ai.global.update': '更新平台 AI 配置',
  'ai.global.delete': '删除平台 AI 配置',
  'ai.personal.update': '更新个人 API 配置',
  'ai.personal.delete': '删除个人 API 配置',
  'ai.plan.assign': '分配 AI 套餐',
  'ai.plan.update': '更新 AI 套餐',
  'ai.plan.redeem': '兑换 AI 套餐',
  'ai.redemption.create': '创建兑换码',
  'ai.redemption.revoke': '撤销兑换码',
  'ai.usage.redeem': '兑换 AI 用量',
  'ai.usage_code.create': '创建用量码',
  'ai.usage_code.revoke': '撤销用量码',
  // 认证
  'auth.login': '登录',
  'auth.logout': '退出登录',
  'auth.password': '修改密码',
  'auth.policy.save': '修改密码策略',
  'auth.recovery.rotate': '轮换恢复码',
  'auth.session.revoke': '撤销会话',
  'auth.totp.enable': '启用两步验证',
  'auth.totp.disable': '关闭两步验证',
  'auth.totp.failed': '两步验证失败',
  // 终端
  'terminal.open': '打开终端',
  'terminal.close': '关闭终端',
  'terminal.write': '终端输入',
  'terminal.cwd': '切换终端目录',
  'terminal.share': '分享终端会话',
  'terminal.share.revoke': '撤销会话分享',
  'terminal.danger': '危险命令拦截',
  'terminal.confirm': '危险命令确认',
  // 文件管理
  'file.create': '新建文件',
  'file.edit': '编辑文件',
  'file.delete': '删除文件',
  'file.rename': '重命名',
  'file.move': '移动文件',
  'file.copy': '复制文件',
  'file.mkdir': '新建目录',
  'file.upload': '上传文件',
  'file.upload.complete': '上传完成',
  'file.download': '下载文件',
  'file.chmod': '修改权限',
  'file.chown': '修改属主',
  'file.compress': '压缩文件',
  'file.extract': '解压文件',
  // 主机
  'host.create': '添加主机',
  'host.update': '修改主机',
  'host.edit': '修改主机',
  'host.delete': '删除主机',
  'host.connect': '连接主机',
  'host.view': '查看主机信息',
  'host.probe': '探测主机指纹',
  'host.trust': '信任主机指纹',
  'host.acl': '修改主机授权',
  // 命令执行
  'command.execute': '执行命令',
  'command.blocked': '命令被拦截',
  'command.confirm': '确认危险命令',
  // 进程
  'process.signal': '发送进程信号',
  'process.renice': '调整进程优先级',
  // 快捷命令
  'snippet.create': '新建快捷命令',
  'snippet.update': '修改快捷命令',
  'snippet.delete': '删除快捷命令',
  // 用户与角色
  'user.role': '修改用户角色',
  'user.ban': '封禁用户',
  'user.unban': '解封用户',
  'user.disable': '停用用户',
  'role.save': '保存角色',
  'role.delete': '删除角色',
  // 凭据 / 密钥
  'credential.save': '保存凭据',
  'credential.delete': '删除凭据',
  'agent.key.rotate': '轮换 Agent 密钥',
  'agent.key.revoke': '吊销 Agent 密钥',
  // 告警与公告
  'alert.channel.save': '保存告警渠道',
  'alert.rule.save': '保存告警规则',
  'announcement.save': '发布公告',
  // 系统
  'crontab.save': '保存定时任务',
  'system.config.save': '保存系统配置',
  'danger.rules': '更新危险命令规则',
  'desktop.open': '打开远程桌面',
  'desktop.close': '关闭远程桌面',
  'recording.start': '开始录制',
  'tunnel.open': '建立隧道',
  'tunnel.close': '关闭隧道',
}

// 按前缀推断的兜底中文，避免新增操作名退化成纯英文
const PREFIX_LABELS = {
  ai: 'AI 操作',
  auth: '认证操作',
  terminal: '终端操作',
  file: '文件操作',
  host: '主机操作',
  command: '命令操作',
  process: '进程操作',
  snippet: '快捷命令',
  user: '用户管理',
  role: '角色管理',
  credential: '凭据管理',
  agent: 'Agent 密钥',
  alert: '告警设置',
  announcement: '公告',
  system: '系统设置',
  danger: '危险命令规则',
  desktop: '远程桌面',
  recording: '屏幕录制',
  tunnel: '端口隧道',
  crontab: '定时任务',
}

// 操作分类 → 用于给每行配一个语义色
export function actionTone(action = '') {
  const prefix = action.split('.')[0]
  if (prefix === 'auth') return 'auth'
  if (prefix === 'ai') return 'ai'
  if (prefix === 'terminal' || prefix === 'command' || prefix === 'process') return 'term'
  if (prefix === 'file') return 'file'
  if (prefix === 'host' || prefix === 'credential' || prefix === 'agent') return 'host'
  if (prefix === 'user' || prefix === 'role' || prefix === 'alert' || prefix === 'announcement') return 'admin'
  return 'default'
}

export function actionLabel(action = '') {
  if (!action) return '未知操作'
  const known = ACTION_LABELS[action]
  if (known) return known
  // 未收录的新操作：用前缀归类，后半段保留原样便于识别
  const [prefix, ...rest] = action.split('.')
  const base = PREFIX_LABELS[prefix]
  if (base && rest.length) return `${base} · ${rest.join('.')}`
  return base || action
}

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const SHORT_ID_RE = /^[0-9a-f]{8,32}$/i

// 详情可视化：返回 { text: 中文主文案, raw: 原始值, tone?: 'ok'|'fail'|'muted' }
// action 可选，用于把裸 UUID 说清楚是「会话」「配置」还是别的
export function detailView(detail = '', action = '') {
  const raw = String(detail || '').trim()
  const done = (text, tone) => ({ text, raw, tone })

  if (!raw) return { text: '--', raw: '', tone: 'muted' }

  // AI 自动任务：rounds:3 tools:4
  let m = raw.match(/^rounds:(\d+)\s+tools:(\d+)$/)
  if (m) return done(`${m[1]} 轮 · ${m[2]} 次工具调用`)

  // 命令执行：sha256:abcd1234 exit:0
  m = raw.match(/^sha256:([0-9a-f]+)\s+exit:(-?\d+)$/i)
  if (m) return done(`退出码 ${m[2]} · 摘要 ${m[1]}`, m[2] === '0' ? 'ok' : 'fail')

  // 纯退出码：exit:0
  m = raw.match(/^exit:(-?\d+)$/)
  if (m) return done(`退出码 ${m[1]}`, m[1] === '0' ? 'ok' : 'fail')

  // 兑换码：plan:xxx duration:xxx count:N
  m = raw.match(/^plan:([^\s]+)\s+duration:([^\s]+)\s+count:(\d+)$/)
  if (m) return done(`套餐 ${m[1]} · 时长 ${m[2]} · ${m[3]} 次`)

  // 用量码：uses:N validity:N count:N
  m = raw.match(/^uses:(\d+)\s+validity:(\d+)\s+count:(\d+)$/)
  if (m) return done(`可用 ${m[1]} 次 · 有效期 ${m[2]} 天 · 数量 ${m[3]}`)

  // 进程信号：PID 123 SIGTERM
  m = raw.match(/^PID (\d+) SIG(\w+)$/)
  if (m) return done(`进程 ${m[1]} · 信号 ${m[2]}`)

  // 进程优先级：PID 123 nice 5
  m = raw.match(/^PID (\d+) nice (-?\d+)$/)
  if (m) return done(`进程 ${m[1]} · 优先级 ${m[2]}`)

  // 修改权限：/path 0755
  m = raw.match(/^(\S+)\s+(\d{3,4})$/)
  if (m) return done(`权限改为 ${m[2]} · ${m[1]}`)

  // 修改属主：/path 1000:1000
  m = raw.match(/^(\S+)\s+(\d+):(\d+)$/)
  if (m) return done(`属主改为 ${m[2]}:${m[3]} · ${m[1]}`)

  // 源 → 目标
  m = raw.match(/^(.+?)\s*->\s*(.+)$/)
  if (m) return done(`${m[1]} → ${m[2]}`)

  // 快捷命令：personal:重启服务 / global:查看磁盘
  m = raw.match(/^(personal|global):(.+)$/)
  if (m) return done(`${m[1] === 'personal' ? '个人' : '全局'} · ${m[2]}`)

  // 少量固定英文词
  const WORDS = {
    success: ['登录成功', 'ok'],
    failed: ['失败', 'fail'],
    changed: ['已修改', 'ok'],
    blocked: ['已拦截', 'fail'],
    'host key changed': ['主机指纹已变化', 'fail'],
    'network error': ['网络错误', 'fail'],
  }
  if (WORDS[raw]) return done(WORDS[raw][0], WORDS[raw][1])

  // 纯 UUID（会话 / 配置 ID）：按操作类型说明它是什么，完整值留在 raw
  if (UUID_RE.test(raw)) {
    const kind = action.startsWith('terminal.') ? '会话'
      : action.startsWith('ai.global') || action.startsWith('ai.personal') ? '配置'
      : action.startsWith('ai.plan') ? '套餐'
      : action.startsWith('ai.redemption') || action.startsWith('ai.usage') ? '兑换码'
      : action.startsWith('auth.session') ? '会话'
      : action.startsWith('recording.') ? '录制'
      : action.startsWith('tunnel.') ? '隧道'
      : action.startsWith('credential.') ? '凭据'
      : 'ID'
    return done(`${kind} ${raw.slice(0, 8)}`)
  }

  // 8~32 位十六进制短 ID
  if (SHORT_ID_RE.test(raw)) return done(`ID ${raw.slice(0, 8)}`)

  return done(raw)
}
