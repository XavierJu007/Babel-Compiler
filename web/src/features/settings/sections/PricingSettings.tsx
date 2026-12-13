import type { ProfileDraft } from '../useSettingsDraft';

export interface PricingSettingsProps {
  draft: ProfileDraft;
  encodingOptions: string[];
  isSubmitting: boolean;
  onUpdateDraft: (patch: Partial<ProfileDraft>) => void;
}

export default function PricingSettings({
  draft,
  encodingOptions,
  isSubmitting,
  onUpdateDraft,
}: PricingSettingsProps) {
  return (
    <section className="babel-hairline-panel space-y-4 p-4" aria-label="成本与计量">
      <div className="border-b border-[var(--border-hairline)] pb-2.5">
        <div className="flex items-center gap-2">
          <span className="font-mono text-xs font-medium text-[var(--status-ok)]">05 · COST LEDGER</span>
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">成本与计量</h2>
        </div>
        <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
          单价将在请求发生时刻写入成本账本价格快照，后续修改不会篡改历史净节省记录。
        </p>
      </div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-5">
        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">Token 编码</span>
          <select
            aria-label="目标 Token 编码"
            disabled={isSubmitting}
            value={draft.tokenEncoding}
            onChange={(e) => onUpdateDraft({ tokenEncoding: e.target.value })}
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
          >
            {encodingOptions.map((enc) => (
              <option key={enc} value={enc}>
                {enc}
              </option>
            ))}
          </select>
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">消费输入 USD/1M</span>
          <input
            type="number"
            min={0}
            step="0.001"
            aria-label="消费输入单价"
            disabled={isSubmitting}
            value={draft.consumerInputPrice}
            onChange={(e) => onUpdateDraft({ consumerInputPrice: e.target.value })}
            placeholder="3.00"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">编译输入 USD/1M</span>
          <input
            type="number"
            min={0}
            step="0.001"
            aria-label="编译输入单价"
            disabled={isSubmitting}
            value={draft.compilerInputPrice}
            onChange={(e) => onUpdateDraft({ compilerInputPrice: e.target.value })}
            placeholder="0.14"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">编译输出 USD/1M</span>
          <input
            type="number"
            min={0}
            step="0.001"
            aria-label="编译输出单价"
            disabled={isSubmitting}
            value={draft.compilerOutputPrice}
            onChange={(e) => onUpdateDraft({ compilerOutputPrice: e.target.value })}
            placeholder="0.28"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">缓存读取折扣 [0..1]</span>
          <input
            type="number"
            min={0}
            max={1}
            step="0.05"
            aria-label="缓存读取折扣率"
            disabled={isSubmitting}
            value={draft.cacheReadDiscount}
            onChange={(e) => onUpdateDraft({ cacheReadDiscount: e.target.value })}
            placeholder="0.9"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
          />
        </label>
      </div>
    </section>
  );
}
