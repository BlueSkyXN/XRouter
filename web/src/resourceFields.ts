import type { Row } from './shared';

export const resourceNames: Record<string, string> = {
  providers: 'Provider 供应商', accounts: 'Account 账号', models: 'Model 逻辑模型',
  targets: 'Target 部署', pools: 'Pool 资源池', routes: 'Route 策略与 Flow',
  routing_profiles: 'Routing Profile', services: '服务与请求预算',
};

type Control = 'text' | 'number' | 'integer' | 'boolean' | 'select' | 'multiple' | 'tags' | 'prompt';
export type Field = { key: string; title: string; control: Control; options?: string[] };
export type Group = { title: string; fields: Field[]; help?: string; list?: string };
const field = (key: string, title: string, control: Control = 'text', options?: string[]): Field => ({ key, title, control, options });
const select = (key: string, title: string, options: string[]) => field(key, title, 'select', options);
const multi = (key: string, title: string, options: string[]) => field(key, title, 'multiple', options);
const int = (key: string, title: string) => field(key, title, 'integer');
const bool = (key: string, title: string) => field(key, title, 'boolean');
const num = (key: string, title: string) => field(key, title, 'number');
const weights = Object.entries({ quality: '质量', cost: '成本', latency: '延迟', reliability: '可靠性', capability: '能力', cache: '缓存', sticky: '亲和', judge: 'Judge' }).map(([key, title]) => num('weights.' + key, title + '权重'));
const capabilities = (key: string) => ['chat', 'responses', 'vision', 'tools', 'json', 'json_schema', 'reasoning'].map(name => bool(key + '.' + name, name));

const flows = [
  'parallel_synthesize_v2', 'map_reduce_specialists_v2', 'parallel_judge_select_v2', 'best_of_n_v2',
  'propose_critique_revise_v2', 'serial_chain_relay_v2', 'verify_then_escalate_v2', 'cascade_budget_v2',
  'dual_path_tool_acting_v2', 'hedged_race_v1', 'judge_after_race_v1',
];
const standaloneFlows = ['parallel_race_max_output_v1', 'boundary_guard_race_v1', 'effort_ladder_race_v1', 'serial_boundary_escalate_v1', 'shadow_evaluation_v1'];

export function fieldGroups(kind: string, row: Row, config: Row, standalone: boolean): Group[] {
  const ids = (name: string) => Object.keys(config[name] ?? {}).sort();
  const target = (key: string, title: string) => select(key, title, ids('targets'));
  const targets = (key: string, title: string) => multi(key, title, ids('targets'));
  const pools = (type: string) => ids('pools').filter(id => config.pools[id]?.kind === type);
  switch (kind) {
    case 'providers': return [{ title: '供应商与协议', fields: [
      field('kind', '供应商类型'), select('adapter', '适配器', ['openai_http_v1', 'openai_compatible_http_v1']),
      multi('protocols', '支持的协议', ['chat', 'responses']), field('error_class', '错误分类'),
    ] }];
    case 'accounts': return [
      { title: '连接与凭据引用', fields: [
        select('provider', '供应商', ids('providers')), field('base_url', '上游地址'),
        field('credential_ref.env', '凭据环境变量名'), field('credential_ref.secret', '凭据版本 ID'),
        bool('enabled', '启用账号'), field('failure_domain', '故障域'),
      ], help: '环境变量名与凭据版本只填一项。切换来源时先清空原引用。请在上游凭据页创建版本，不要在这里填写 Key。' },
      { title: '调度与限额', fields: [
        int('priority', '优先级（数值越大越优先）'), int('weight', '同优先级权重'), int('max_inflight', '并发上限'),
        int('rpm', '每分钟请求数'), int('tpm', '每分钟 Token'),
      ] },
    ];
    case 'models': return [
      { title: '逻辑模型', fields: [
        field('family', '系列'), select('deployment_pool', '部署池', pools('target_pool')),
        int('context_window', '上下文窗口'), int('max_output_tokens', '最大输出 Token'),
      ] },
      { title: '协议与能力', fields: capabilities('capabilities'), help: '至少启用 chat 或 responses。' },
      { title: '质量与观测先验', fields: [
        num('quality', '质量'), int('quality_samples', '质量样本数'), num('reliability', '可靠性'), num('latency_ms', '延迟（ms）'),
        num('cache_support_score', '缓存支持'), num('uncertainty_prior', '不确定性'),
        ...['default', 'code', 'reasoning', 'math', 'planning', 'writing', 'extraction', 'tool_use', 'long_context', 'risk'].map(task => num('quality_priors.' + task, task + ' 质量先验')),
      ] },
    ];
    case 'targets': return [
      { title: '部署绑定', fields: [
        select('model', '逻辑模型', ids('models')), select('account', '账号', ids('accounts')),
        field('upstream_model', '上游模型名'), select('protocol', '协议', ['chat', 'responses']),
        field('tags', '标签', 'tags'), int('max_inflight', '并发上限'), field('failure_domain', '故障域'),
      ] },
      { title: '价率', help: '请按上游报价填写币种和每单位的 Token 数。价格未知时不要填零代替。', fields: [
        bool('pricing.known', '价格已知'), field('pricing.currency', '币种'), int('pricing.unit_tokens', '每单位 Token'),
        num('pricing.cost_in', '输入单价'), num('pricing.cost_out', '输出单价'),
      ] },
      { title: '覆盖模型能力', help: '留空沿用模型定义。', fields: capabilities('capability_overrides') },
    ];
    case 'pools': return [{ title: '成员与回退顺序', help: '回退顺序只允许选择本池成员，按选择次序保存。', fields: [
      select('kind', '资源池类型', ['model_pool', 'target_pool']),
      ...(row.kind === 'target_pool' || row.targets?.length ? [targets('targets', '部署成员')] : []),
      ...(row.kind === 'model_pool' || row.models?.length ? [multi('models', '模型成员', ids('models'))] : []),
      multi('fallback_order', '回退顺序', (row.kind === 'model_pool' ? row.models : row.targets) ?? []),
    ] }];
    case 'routing_profiles': return [
      { title: '评分尺度', help: '尺度按 Core 配置单位填写，不设置请求金额上限。', fields: [
        select('version', '版本', ['two_stage_v1']), field('currency', '币种'), num('cost_scale', '成本尺度'),
        num('latency_scale_ms', '延迟尺度（ms）'), num('prior_strength', '先验强度'), int('unbounded_load_capacity', '无并发限额时的参考容量'),
        num('soft_affinity_load_limit', '软亲和负载阈值'), num('rule_max_adjustment', '规则最大调整幅度'),
      ] },
      { title: '评分权重', fields: [...weights, num('task_match_weight', '任务匹配权重'), num('quality_base_weight', '基础质量权重'),
        num('model_uncertainty_weight', '模型不确定性权重'), num('deployment_uncertainty_weight', '部署不确定性权重'), num('load_weight', '负载权重')] },
      { title: '输入特征与 Token 估算', fields: [
        ...['length', 'structure', 'tools', 'vision', 'reasoning', 'code', 'planning', 'conversation'].map(key => num('features.' + key, key + ' 权重')),
        int('features.output_tokens', '默认输出 Token'), int('features.image_tokens', '图像 Token'),
      ] },
    ];
    case 'services': return [
      { title: '服务范围', fields: [select('route', '绑定 Route', ids('routes')), targets('targets', '允许的部署')] },
      { title: '单请求预算', help: '调用上限必须是 1 至 1024。其他项留空或填 0 沿用 Core 默认值，成本上限为 0 时不设金额限制。预算仅用于服务执行。', fields: [
        int('max_calls', '调用上限'), int('max_parallel', '并行上限'), int('max_probe_calls', '探测上限'),
        int('max_background_calls', '后台上限'), int('deadline_ms', '截止时间（ms）'),
        int('max_intermediate_bytes', '中间结果上限（字节）'), int('max_request_cost_milli', '成本上限（千分之一货币单位）'),
      ] },
    ];
  }
  const routeKind = row.kind || row.type || 'direct';
  const auto = ['auto', 'smart_router', 'smart'].includes(routeKind);
  const mov = ['mov', 'multi', 'multi_model'].includes(routeKind);
  const flow = typeof row.flow === 'string' ? row.flow : '';
  const groups: Group[] = [{ title: '路由入口', fields: [
    select('kind', '策略类型', standalone ? ['direct', 'auto', 'mov', 'moa', 'passthrough'] : ['direct', 'auto', 'mov']),
    field('match_prefixes', '匹配前缀', 'tags'), target('target', '固定部署'), targets('candidates', '候选部署（按顺序）'), targets('fallbacks', '回退部署'),
    ...(auto || row.algorithm ? [select('algorithm', '调度算法', ['two_stage_v1'])] : []),
  ], help: '变更策略类型后请检查原有参数，未编辑的字段仍会保留。服务能否发布由 Core 校验。' }];
  if (auto || row.profile || row.model_pool) groups.push(
    { title: '模型选择与激活', help: '命名 Profile 与显式权重互斥。已有权重时请先清除，或直接修改这些权重。', fields: [
      select('profile', '命名 Profile', ids('routing_profiles')), select('model_pool', '模型池', pools('model_pool')),
      select('objective', '目标', ['balanced', 'quality', 'latency', 'cost']), int('sticky_ttl_seconds', '亲和时长（秒）'),
      select('multi_model', '多模型激活', ['never', 'auto', 'always']), select('moa_route', '激活的路由', ids('routes')),
      num('moa_complexity_threshold', '复杂度阈值'), num('moa_margin_threshold', '分差阈值'),
      bool('prefix_cache.enabled', '前缀亲和'), num('prefix_cache.weight', '前缀权重'), int('prefix_cache.prefix_chars', '前缀字符数'), int('prefix_cache.min_prefix_chars', '最短前缀字符数'),
    ] },
    { title: '显式权重', fields: weights },
    { title: '关键词规则', list: 'keyword_rules', fields: [
      field('name', '规则名'), field('any', '任一关键词', 'tags'), field('all', '全部关键词', 'tags'),
      targets('targets', '部署'), field('tags', '标签', 'tags'), num('boost', '加分'), num('penalty', '扣分'), bool('require', '必须匹配'),
    ] },
  );
  if (mov || routeKind === 'moa' || row.flow) groups.push(
    { title: 'Flow 编排', fields: [
      ...(mov ? [select('flow', 'Flow', standalone ? [...flows, ...standaloneFlows] : flows)] : []),
      targets('references', '参考部署'), target('aggregator', '汇总部署'), int('parallelism', '并行度'),
      ...(flow === 'parallel_synthesize_v2' ? [int('quorum', '最少成功数')] : []),
      ...(flow === 'map_reduce_specialists_v2' ? [int('max_subtasks', '最多拆分子任务')] : []),
      ...(flow === 'best_of_n_v2' ? [int('sample_min', '首批样本数'), int('sample_max', '样本上限')] : []),
      ...(flow === 'hedged_race_v1' ? [int('hedge_threshold_ms', '备用启动阈值（ms）')] : []),
      ...(flow === 'parallel_synthesize_v1' || routeKind === 'moa' ? [bool('allow_partial', '允许部分结果')] : []),
    ] },
  );
  if (routeKind === 'moa' || /synthesize|best_of_n|parallel_judge_select/.test(flow)) {
    const fields = [field('reference_prompt', '参考回答提示词', 'prompt')];
    if (!flow.includes('judge_select')) fields.push(field('synthesis_prompt', '汇总提示词', 'prompt'));
    groups.push({ title: '合成 Prompt', fields });
  }
  if (mov && /judge|verify/.test(flow)) groups.push({ title: '评判与验证', fields: [target('judge.target', 'Judge 部署')] });
  if (auto) groups.push({ title: 'Judge 与 Prompt', fields: [
    bool('judge.enabled', '启用路由 Judge'), target('judge.target', 'Judge 部署'), targets('judge.candidates', 'Judge 候选'),
    int('judge.timeout_ms', '超时（ms）'), num('judge.weight', '调整权重'), num('judge.margin_threshold', '分差阈值'),
    num('judge.complexity_threshold', '复杂度阈值'), field('judge.prompt', 'Judge 提示词', 'prompt'),
  ] });
  const rankedRace = flow !== 'hedged_race_v1' && !flow.includes('cascade');
  if (mov && /race|boundary|cascade/.test(flow)) groups.push({ title: 'Race 与 Guard', fields: [
    ...(!flow.includes('cascade') ? [targets('race.targets', '竞速部署')] : []),
    int('race.min_visible_tokens', '最少可见 Token'),
    int('race.boundary_start', '起始边界'), int('race.boundary_step', '边界步长'), int('race.boundary_tolerance', '容差'),
    ...(rankedRace ? [select('race.selection', '选择策略', ['max_output', 'usage_total', 'boundary_aware', 'fastest_acceptable']),
    int('race.replicas', '副本数'), field('race.efforts', '推理强度顺序', 'tags'),
    num('race.boundary_penalty', '边界扣分'), num('race.incomplete_penalty', '不完整扣分'), num('race.visible_weight', '可见输出权重'),
    num('race.output_weight', '输出权重'), num('race.reasoning_weight', '推理权重'), num('race.latency_weight', '时延权重')] : []),
  ], help: 'Guard 依据可见输出、完成状态与用量信号判定。缺少证据时结果可能为 unknown。' });
  if (standalone || row.shadow_targets?.length || row.serial_listeners?.length) {
    groups.push({ title: '旁路', fields: [targets('shadow_targets', 'Shadow 部署')] });
    groups.push({ title: '串行监听', list: 'serial_listeners', fields: [
      field('name', '名称'), target('target', '部署'), bool('include_response', '包含回答'), num('sample_rate', '采样率'),
      int('timeout_ms', '超时（ms）'), field('prompt', '监听提示词', 'prompt'),
    ] });
  }
  return groups;
}
