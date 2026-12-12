import { BookMarked, History, Trash2 } from 'lucide-react';
import Button from '../ui/Button';

export interface CompileHistoryRecord {
  ts: string;
  strategy: string;
  text: string;
  compiled: string;
  origTok?: number;
  compTok?: number;
  elapsedMs?: number;
  validationStatus?: string;
}

export const DEMO_PROMPTS: Record<string, { label: string; text: string }> = {
  sop: {
    label: '示例：长篇退款 SOP',
    text: `你是电商平台售后运营中心的执行助理，负责按本 SOP 处理订单退款、逆向物流与账务冲销，并在每一步留下可追溯的操作记录。工作目标是：在不损害商家与平台资金安全的前提下，把单笔退款的处理时长控制在 48 小时以内，同时保证库存、优惠券、积分与发票四类数据的一致性。

一、受理资格判定
1. 可自助受理：订单状态为「已支付未发货」，或「已签收未超过 7 天」且商品未拆封。
2. 需人工审批：已签收超过 7 天但未超过 15 天，需上传凭证并由售后主管审批；超过 15 天的订单不得直接退款，只能走特殊申诉通道并抄送财务。
3. 不可受理：虚拟商品已激活、定制类商品已进入生产、跨境订单已清关、赠品单独退换、以及参与「满 3 件 8 折」且已拆单的订单，均不支持自助退款。

二、金额分级与审批链
1. 单笔不超过 99 元：一线客服可直接处理，无需审批。
2. 99 元至 500 元：需主管审批，审批超时 2 小时自动升级至售后经理。
3. 500 元至 2000 元：需售后经理与财务双签，缺一不可。
4. 超过 2000 元：必须走线下复核会签，禁止线上直接放款。`,
  },
  agent: {
    label: '示例：编程 Agent 规范 (EN)',
    text: `You are an autonomous coding agent operating on a production repository. Follow these constraints strictly:
1. Always inspect existing callers and tests before modifying any public function signature or HTTP route.
2. Never run destructive git commands such as git reset --hard, push --force, or branch deletion without explicit user confirmation.
3. Never commit secrets, API keys, JWT tokens, or database credentials; redact them immediately if spotted in logs.
4. Keep edits strictly scoped to files related to the task; do not reformat unrelated files or delete existing comments/docstrings.
5. After editing code, run the full unit test suite and linter, and report only exact observed output counts.`,
  },
  json: {
    label: '示例：JSON Schema (<1ms)',
    text: `{
  "service": "order-refund-gateway",
  "version": "2.4.0",
  "limits": {
    "max_single_amount": 2000,
    "auto_approve_under": 99,
    "idempotency_ttl_seconds": 300
  },
  "required_headers": ["Authorization", "X-Request-Id", "X-Signature-256"],
  "strict_invariants": ["never_delete_ledger", "never_refund_over_paid_amount"]
}`,
  },
  short: {
    label: '示例：短文本直通 (<1ms)',
    text: '禁止删除线上订单流水，单笔退款金额 >= 500 元必须经售后主管与财务双签审批。',
  },
};

export const LOGIC_OPERATORS = [
  { sym: '∵', name: '因为' },
  { sym: '⇒', name: '蕴涵' },
  { sym: '∧', name: '且' },
  { sym: '∨', name: '或' },
  { sym: '¬', name: '否定' },
  { sym: '∈', name: '属于' },
  { sym: '∉', name: '不属于' },
  { sym: '∅', name: '空集' },
  { sym: '∀', name: '全部' },
  { sym: '∃', name: '存在' },
  { sym: '⇔', name: '当且仅当' },
  { sym: '>=', name: '大于等于' },
] as const;

export interface CompileHistoryDrawerProps {
  records: CompileHistoryRecord[];
  onSelect: (record: CompileHistoryRecord) => void;
  onClear: () => void;
}

export function CompileHistoryDrawer({ records, onSelect, onClear }: CompileHistoryDrawerProps) {
  return (
    <div className="babel-hairline-panel space-y-2.5 p-3" aria-label="本地编译历史">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <History className="h-3.5 w-3.5 text-[var(--text-muted)]" aria-hidden="true" />
          <span className="text-xs font-semibold text-[var(--text-primary)]">最近编译记录</span>
          <span className="font-mono text-[11px] text-[var(--text-muted)]">仅保存在当前浏览器</span>
        </div>
        {records.length > 0 && (
          <Button size="sm" variant="ghost" onClick={onClear}>
            <Trash2 className="h-3 w-3" aria-hidden="true" />
            <span>清空历史</span>
          </Button>
        )}
      </div>

      {records.length === 0 ? (
        <div className="flex items-center gap-2 rounded-[4px] border border-dashed border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-4 text-xs text-[var(--text-muted)]">
          <BookMarked className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <span>暂无本地编译记录。每次编译完成后会自动记录在此。</span>
        </div>
      ) : (
        <div className="grid grid-cols-1 gap-1.5 sm:grid-cols-2 lg:grid-cols-3">
          {records.map((entry, idx) => (
            <button
              key={`${entry.ts}-${idx}`}
              type="button"
              onClick={() => onSelect(entry)}
              className="flex flex-col gap-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-2.5 text-left transition-colors hover:border-[var(--border-strong)] hover:bg-[var(--bg-surface-2)]"
            >
              <div className="flex w-full items-center justify-between gap-2 font-mono text-[11px] text-[var(--text-muted)] tabular-nums">
                <span>
                  {entry.ts} · {entry.strategy}
                </span>
                <span>
                  {entry.origTok ?? '?'}→{entry.compTok ?? '?'} tok
                </span>
              </div>
              <div className="line-clamp-2 text-xs text-[var(--text-secondary)]">
                {entry.text.replace(/\s+/g, ' ').slice(0, 96)}
              </div>
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
