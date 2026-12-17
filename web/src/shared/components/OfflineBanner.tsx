import { useEffect, useRef, useState } from 'react';
import { Check, Copy, RefreshCw, Stethoscope, WifiOff } from 'lucide-react';
import { copyToClipboard } from '../../components/proxy/formatters';
import Button from '../../components/ui/Button';
import { useRuntime, useStaleSeconds } from '../../runtime/RuntimeContext';
import { resolveInstanceContext } from '../formatting/instance';
import { formatClockTime } from '../formatting/tokens';

function OfflineStaleNotice({ lastUpdatedAt }: { lastUpdatedAt: number }) {
  const staleSeconds = useStaleSeconds(lastUpdatedAt, true);
  return <>当前显示的是 {staleSeconds} 秒前的过期数据。依赖在线服务的操作已暂停。</>;
}

export default function OfflineBanner() {
  const { connection, lastUpdatedAt, error, reconnecting, reconnect, health } = useRuntime();
  const [diagOpen, setDiagOpen] = useState(false);
  const [copied, setCopied] = useState(false);
  const copyTimerRef = useRef<number | null>(null);

  useEffect(() => {
    if (connection !== 'offline' && copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
      setCopied(false);
    }
  }, [connection]);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
    };
  }, []);

  if (connection !== 'offline') return null;

  const instanceCtx = resolveInstanceContext(health);

  const handleCopyDoctor = async () => {
    const ok = await copyToClipboard(`${instanceCtx.doctorCmd} --json`);
    if (ok) {
      setCopied(true);
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopied(false);
      }, 1800);
    }
  };

  return (
    <div
      role="alert"
      data-testid="offline-banner"
      className="border-b border-[var(--status-error)] bg-[var(--status-error-tint)] px-4 py-2.5 text-xs text-[var(--text-primary)]"
    >
      <div className="mx-auto flex max-w-[1440px] flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 items-start gap-2.5">
          <span className="mt-0.5 inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[4px] border border-[var(--status-error)] bg-[var(--bg-surface)] text-[var(--status-error)]">
            <WifiOff className="h-3.5 w-3.5" aria-hidden="true" />
          </span>
          <div className="min-w-0 space-y-0.5">
            <div className="flex flex-wrap items-center gap-2 font-semibold text-[var(--status-error)]">
              <span>● 服务已断开</span>
              <span className="font-mono font-normal text-[var(--text-secondary)] tabular-nums">
                {lastUpdatedAt ? `最后一次同步：${formatClockTime(lastUpdatedAt)}` : '尚未成功同步'}
              </span>
            </div>
            <p className="m-0 text-xs text-[var(--text-secondary)] tabular-nums">
              {lastUpdatedAt ? (
                <OfflineStaleNotice lastUpdatedAt={lastUpdatedAt} />
              ) : (
                '无法连接到 Babel 本地代理进程。请确认服务仍在运行后重新连接。'
              )}
            </p>
          </div>
        </div>

        <div className="flex shrink-0 flex-wrap items-center gap-2">
          <Button size="sm" variant="primary" loading={reconnecting} onClick={() => void reconnect()}>
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
            <span>重新连接</span>
          </Button>
          <Button
            size="sm"
            variant="secondary"
            aria-expanded={diagOpen}
            onClick={() => setDiagOpen((prev) => !prev)}
          >
            <Stethoscope className="h-3.5 w-3.5" aria-hidden="true" />
            <span>查看诊断</span>
          </Button>
        </div>
      </div>

      {diagOpen && (
        <div
          data-testid="offline-diagnostics"
          className="mx-auto mt-2.5 max-w-[1440px] space-y-2 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-3 font-mono text-xs text-[var(--text-secondary)]"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span>
              目标地址：<strong className="text-[var(--text-primary)]">{instanceCtx.origin}</strong>（监听{' '}
              {instanceCtx.listenAddr}）
            </span>
            {error && <span className="text-[var(--status-error)]">最近错误：{error}</span>}
          </div>
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-2.5 py-2">
            <code className="text-[var(--text-primary)]">{instanceCtx.doctorCmd} --json</code>
            <Button size="sm" variant="ghost" onClick={() => void handleCopyDoctor()}>
              {copied ? (
                <>
                  <Check className="h-3 w-3 text-[var(--status-ok)]" aria-hidden="true" />
                  <span className="text-[var(--status-ok)]">已复制</span>
                </>
              ) : (
                <>
                  <Copy className="h-3 w-3" aria-hidden="true" />
                  <span>复制诊断命令</span>
                </>
              )}
            </Button>
          </div>
          <div className="text-[var(--text-muted)]">
            若本地代理已退出，可在终端重新启动：<code>babel serve {instanceCtx.listenAddr}</code>
          </div>
        </div>
      )}
    </div>
  );
}
