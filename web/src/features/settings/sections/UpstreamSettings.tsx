import { Globe, Stethoscope } from 'lucide-react';
import type { ProxyProtocolId, TestUpstreamResponse } from '../../../api/types';
import Button from '../../../components/ui/Button';
import StatusTag from '../../../components/ui/StatusTag';
import ProxyDiagnosticsPanel from '../../proxy/components/ProxyDiagnosticsPanel';
import type { ProfileDraft } from '../useSettingsDraft';

export interface UpstreamSettingsProps {
  draft: ProfileDraft;
  isOffline: boolean;
  isSubmitting: boolean;
  testingUpstreamProto: ProxyProtocolId | null;
  upstreamProbe: TestUpstreamResponse | null;
  upstreamProbeErr: string;
  proxyChainTestOpen: boolean;
  onToggleProxyChainTest: () => void;
  onUpdateDraft: (patch: Partial<ProfileDraft>) => void;
  onTestUpstream: (protocol: ProxyProtocolId) => void;
  onRefreshHealth?: () => void | Promise<void>;
}

export default function UpstreamSettings({
  draft,
  isOffline,
  isSubmitting,
  testingUpstreamProto,
  upstreamProbe,
  upstreamProbeErr,
  proxyChainTestOpen,
  onToggleProxyChainTest,
  onUpdateDraft,
  onTestUpstream,
  onRefreshHealth,
}: UpstreamSettingsProps) {
  const configuredUpstreams = [
    draft.upstreamAnthropic.trim(),
    draft.upstreamOpenAI.trim(),
    draft.upstreamGemini.trim(),
  ].filter(Boolean).length;

  return (
    <section className="babel-hairline-panel space-y-4 p-4" aria-label="接入与上游">
      <div className="flex flex-wrap items-start justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
        <div>
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-xs font-medium text-[var(--accent-cyan)]">
              01 · UPSTREAM PROFILE
            </span>
            <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">接入与上游</h2>
          </div>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            客户端原本访问的官方或中转站地址（客户端 API Key 原样透传）；未配置 OpenAI 上游时不会静默回退到编译器地址。
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <StatusTag
            tone={configuredUpstreams > 0 ? 'ok' : 'warn'}
            label={configuredUpstreams > 0 ? `已配置 ${configuredUpstreams}/3 协议` : '尚未配置上游'}
          />
          <Button
            size="sm"
            variant={proxyChainTestOpen ? 'primary' : 'secondary'}
            disabled={isOffline}
            aria-expanded={proxyChainTestOpen}
            onClick={onToggleProxyChainTest}
          >
            <Stethoscope className="h-3.5 w-3.5" aria-hidden="true" />
            <span>{proxyChainTestOpen ? '收起完整代理链路测试' : '完整代理链路测试'}</span>
          </Button>
        </div>
      </div>

      <div className="grid grid-cols-1 gap-3 xl:grid-cols-3">
        {(
          [
            {
              proto: 'anthropic' as const,
              label: 'Anthropic 上游地址',
              title: 'Anthropic (/v1/messages)',
              value: draft.upstreamAnthropic,
              placeholder: 'https://api.anthropic.com',
              patchKey: 'upstreamAnthropic' as const,
            },
            {
              proto: 'openai' as const,
              label: 'OpenAI 上游地址',
              title: 'OpenAI (/v1/*)',
              value: draft.upstreamOpenAI,
              placeholder: 'https://api.openai.com/v1',
              patchKey: 'upstreamOpenAI' as const,
            },
            {
              proto: 'gemini' as const,
              label: 'Gemini 上游地址',
              title: 'Gemini (/v1beta/*)',
              value: draft.upstreamGemini,
              placeholder: 'https://generativelanguage.googleapis.com',
              patchKey: 'upstreamGemini' as const,
            },
          ]
        ).map((item) => {
          const configured = Boolean(item.value.trim() || draft.upstreamUrl.trim());
          return (
            <div key={item.proto} className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-medium text-[var(--text-muted)]">{item.title}</span>
                <StatusTag
                  tone={item.value.trim() ? 'ok' : draft.upstreamUrl.trim() ? 'info' : 'neutral'}
                  label={item.value.trim() ? '已配置' : draft.upstreamUrl.trim() ? '通用回退' : '未配置'}
                />
              </div>
              <div className="flex items-center gap-1.5">
                <input
                  type="text"
                  aria-label={item.label}
                  disabled={isSubmitting}
                  value={item.value}
                  onChange={(e) => onUpdateDraft({ [item.patchKey]: e.target.value })}
                  placeholder={item.placeholder}
                  className="h-8 min-w-0 flex-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                />
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={isOffline || isSubmitting || testingUpstreamProto !== null || !configured}
                  loading={testingUpstreamProto === item.proto}
                  onClick={() => onTestUpstream(item.proto)}
                  aria-label={`测试 ${item.proto} 上游连接`}
                >
                  <Globe className="h-3 w-3" aria-hidden="true" />
                  <span>测上游</span>
                </Button>
              </div>
            </div>
          );
        })}
      </div>

      {(upstreamProbe || upstreamProbeErr) && (
        <div
          role="status"
          aria-live="polite"
          className={[
            'rounded-[4px] border px-3 py-2 text-xs',
            upstreamProbeErr || !upstreamProbe?.ok
              ? 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
              : 'border-[var(--status-ok)] bg-[var(--status-ok-tint)] text-[var(--status-ok)]',
          ].join(' ')}
        >
          {upstreamProbeErr
            ? `上游连接测试失败：${upstreamProbeErr}`
            : upstreamProbe
              ? `${upstreamProbe.protocol} 上游${upstreamProbe.ok ? '连通正常' : '连接异常'}：${upstreamProbe.detail}${
                  typeof upstreamProbe.latency_ms === 'number' && !/\d+(?:\.\d+)?\s*ms\b/i.test(upstreamProbe.detail || '')
                    ? ` (${upstreamProbe.latency_ms} ms)`
                    : ''
                }`
              : null}
        </div>
      )}

      {proxyChainTestOpen && (
        <ProxyDiagnosticsPanel
          defaultProtocol={
            draft.upstreamAnthropic.trim()
              ? 'anthropic'
              : draft.upstreamOpenAI.trim()
                ? 'openai'
                : 'gemini'
          }
          onCompleted={() => {
            if (onRefreshHealth) void onRefreshHealth();
          }}
        />
      )}
    </section>
  );
}
