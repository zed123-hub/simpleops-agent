// 开发助手页面共用的文字：阶段和开发单的状态、阶段种类、出处种类、“?”说明。

import type { DevStageBrief, SourceKind, StageKind } from '../../api/devworks'
import { t } from '../../shared/i18n'

/** 阶段状态 */
export const stageStatusText: Record<string, string> = {
  pending: t('未开始'),
  drafting: t('起草中'),
  review: t('待审阅'),
  final: t('已定稿'),
}
export const stageStatusClass: Record<string, string> = { pending: '', drafting: 'running', review: 'empty', final: 'ok' }

/** 阶段种类 */
export const stageKindText: Record<StageKind, string> = { doc: t('文档'), params: t('参数表'), code: t('自动化代码') }

/** 开发单状态 */
export const workStatusText: Record<string, string> = { active: t('进行中'), published: t('已合并') }
export const workStatusClass: Record<string, string> = { active: 'running', published: 'ok' }

/** 参数出处的种类 */
export const sourceKindText: Record<SourceKind, string> = {
  evidence: t('资料'),
  requirement: t('需求'),
  stage: t('前面阶段'),
  base: t('现状'),
  pending: t('待确认'),
  manual: t('人工'),
}
export const sourceKindClass: Record<SourceKind, string> = {
  evidence: 'ok',
  requirement: 'ok',
  stage: 'ok',
  base: 'ok',
  pending: 'error',
  manual: '',
}

/** 检查结果的级别 */
export const checkLevelText: Record<string, string> = { error: t('错误'), warn: t('提醒'), info: t('说明') }
export const checkLevelClass: Record<string, string> = { error: 'error', warn: 'empty', info: '' }

/** 检查结果的分组（页面上按这个顺序显示） */
export const checkGroupOrder = ['constraint', 'consistency', 'network', 'source'] as const
export const checkGroupText: Record<string, string> = {
  constraint: t('组织约束'),
  consistency: t('前后阶段一致'),
  network: t('网络'),
  source: t('出处和内容'),
}

/** 列表里阶段进度的简短说法：“已定稿 v3”“需要更新” */
export function stageBadge(stage: DevStageBrief): { text: string; cls: string } {
  if (stage.stale) return { text: t('需要更新'), cls: 'error' }
  const text = stageStatusText[stage.status] ?? stage.status
  return { text: stage.version ? `${text} v${stage.version}` : text, cls: stageStatusClass[stage.status] ?? '' }
}

/** 页面上的“?”说明（显示见 shared/ui/HelpTip.vue）。\n 换行 */
export const devHelp = {
  page:
    t('让 Agent 协助写运维开发文档：概要设计、详细设计、参数表。一张开发单按阶段推进，每个阶段由 Agent 起草、人审阅修改后定稿，定稿的内容作为下一阶段的依据。\n') +
    t('范本从知识库里选（以前的设计书、参数表），Agent 只参考结构，内容按这次的需求和环境里查到的资料写。\n') +
    t('每个阶段选好合并到“开发资料”的哪一篇（按类别放的项目现状），全部定稿后合并进去，每篇出一个新版本，以后的调查和开发都能查到。自动化代码（Terraform / Ansible / K8s 清单）在下一版提供，而且只生成、不执行。'),
  requirement: t('像交代同事一样写清楚：要建什么、给谁用、规模和约束（例如“三台虚拟机上搭 K8s，一主一从加一台数据库，内网 192.168.10.0/24”）。'),
  focus: t('勾选这次涉及的技术，Agent 会在文档里加对应的章节，参数表里加对应的分类。'),
  templates: t('从知识库里挑以前写过的同类文档当范本，Agent 只学它的结构和写法，不照抄内容。可以不选。'),
  tokenLimit: t('这张开发单所有起草和修改加起来最多用多少 token，用完就不能再让 Agent 起草（人工编辑不受影响）。0 表示不限。'),
  params:
    t('每个参数都要写出处：[E3] 是 Agent 查到的资料、“需求”是开发单里写的、“阶段2”是前面定稿的文档、“现状”是要合并到的那篇参数表里原来就有的值，找不到依据的一律写“待确认”。\n') +
    t('Agent 给了值却没写出处的，程序会把值挪到说明里、改成待确认，所以表里不会有凭空编的值。网络参数（CIDR 重叠、子网越界、对全网开放敏感端口）程序会自动检查，不花 token。'),
  finalize: t('定稿后这一版就是下一阶段的依据。还有待确认的参数、检查出的错误、和前面阶段对不上的地方时会先提醒，确认后也可以定稿。'),
  checks:
    t('程序检查，不花 token：\n') +
    t('出处和内容：参数有没有出处、来源编号存不存在、内容是否完整（跟着这一版保存）。\n') +
    t('网络、组织约束：网段写法和重叠、对全网开放的端口，以及是否符合组织约束（允许的网段、保留网段、禁止开放的端口、必须有的参数）。\n') +
    t('前后阶段一致：和前面阶段、需求比对，同一个名字的值对不上、标的出处里找不到这个值、前面写到的网段地址和组件参数表里没有。\n') +
    t('后三组每次打开时按最新的约束和前面阶段重新算，改了约束或前面的阶段不用重新起草。'),
  constraints:
    t('团队对所有开发单的统一要求，例如网段规划、命名规范、安全基线。每次起草都交给 Agent，要求必须遵守、冲突要明说。\n') +
    t('“规则”几项程序会直接检查参数表：新网段要在允许的网段里、不能和保留网段重叠、不许对 0.0.0.0/0 开放禁止的端口、必须有的参数不能缺。\n') +
    t('项目通用约束对项目的所有环境生效，只有管理员能改；本环境约束只对这个环境生效，运维能改。两份合在一起用。'),
  stale: t('前面的阶段重新打开改过，这一段可能要跟着更新：可以让 Agent 按新的内容修改，或者确认不用改。'),
  merge:
    t('每个阶段的定稿成为它选的那篇开发资料的新版本（没有就新建在类别文件夹里），不复制。版本说明都写这张开发单，所以一张开发单正好是一次改动、一次 Git 提交。\n') +
    t('起草后那篇文档又被人改过、或者要新建的标题已经有了，会先列出来让你确认；被覆盖的那一版留在知识库的版本历史里，随时能恢复。'),
  devDocs:
    t('开发资料是项目的现状：按类别（概要设计、详细设计、参数表……）放在知识库的一个文件夹里，一篇一篇的文档，每次改动出一个新版本。\n') +
    t('开发单只记一次改动（需求、审阅过程、改了哪几篇），定稿后合并进来。\n') +
    t('导出给 Git：把全部开发资料打成 zip（参数表是 YAML），解压到仓库里覆盖，用合并时给的提交说明提交一次。'),
  layout:
    t('类别的名字和顺序每个项目可以自己定（数字前缀只是为了在文件夹里排好顺序）。改名时知识库里已有的文件夹跟着改名，开发单不用动。\n') +
    t('放在各环境的环境库：每个环境的现状各管各的；放在项目通用库：所有环境共用一套，合并要管理员。改了以后，已有的开发资料不会搬家。'),
  target: t('这个阶段定稿后合并到哪一篇：选已有的文档，Agent 起草时会读它的现状，在上面改；选“新建一篇”，合并时在类别文件夹里新建。'),
}
