import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../../api/client';
import type { GuardrailStatusResponse } from '../../api/types';
import { ToastProvider } from '../ui/ToastProvider';
import GuardrailsAndTierSection from './GuardrailsAndTierSection';

const BASE_STATUS: GuardrailStatusResponse = {
  guardrails: {
    loop_detection_enabled: true,
    loop_threshold: 5,
    loop_window_seconds: 300,
    loop_hard_stop: false,
    hourly_budget_usd: 2.5,
    daily_budget_usd: 15,
    budget_hard_stop: false,
  },
  tier_routing: {
    enabled: false,
    fast_model: '',
    fast_upstream_url: '',
    max_prompt_tokens: 1200,
    skip_if_tools_used: true,
  },
  hourly_spend_usd: 0.425,
  daily_spend_usd: 3.12,
  alerts_total: 2,
  recent_alerts: [
    {
      id: 'alert-loop-1',
      timestamp: '2026-12-25 13:10:00',
      kind: 'loop_detected',
      severity: 'warn',
      protocol: 'anthropic',
      model: 'claude-sonnet-4',
      detail: '会话在 300s 内连续 5 次重复工具调用失败',
      repeat_count: 5,
    },
    {
      id: 'alert-budget-2',
      timestamp: '2026-12-25 13:12:00',
      kind: 'hourly_budget',
      severity: 'blocked',
      protocol: 'openai',
      model: 'gpt-5',
      detail: '近 1 小时花费已触及上限并执行 429 拦截',
      spend_usd: 2.51,
      limit_usd: 2.5,
    },
  ],
};

describe('GuardrailsAndTierSection', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('hydrates live spend summary, defaults tier routing OFF with crisp warning, and enforces flat hairline anti-slop rules', async () => {
    vi.spyOn(apiClient, 'getGuardrails').mockResolvedValueOnce(BASE_STATUS);

    render(
      <ToastProvider>
        <GuardrailsAndTierSection isOffline={false} />
      </ToastProvider>,
    );

    const section = await screen.findByTestId('guardrails-and-tier-section');
    expect(within(section).getByRole('heading', { level: 2, name: '防失控护栏与复杂度自动降级' }).className).toContain(
      'text-balance',
    );
    const subHeadings = within(section).getAllByRole('heading', { level: 3 });
    expect(subHeadings).toHaveLength(2);
    for (const heading of subHeadings) {
      expect(heading.className).toContain('text-balance');
    }

    await waitFor(() => {
      expect(screen.getByTestId('guardrails-hourly-spend')).toHaveTextContent('$0.425');
      expect(screen.getByTestId('guardrails-daily-spend')).toHaveTextContent('$3.12');
      expect(screen.getByTestId('guardrails-alerts-total')).toHaveTextContent('2 条');
    });

    // Guardrails defaults hydrated
    expect(screen.getByLabelText('启用死循环检测')).toBeChecked();
    expect((screen.getByLabelText('死循环触发阈值') as HTMLInputElement).value).toBe('5');
    expect((screen.getByLabelText('死循环检测窗口（秒）') as HTMLInputElement).value).toBe('300');
    expect(screen.getByLabelText('死循环硬熔断')).not.toBeChecked();
    expect((screen.getByLabelText('每小时美元预算上限') as HTMLInputElement).value).toBe('2.5');
    expect((screen.getByLabelText('每日美元预算上限') as HTMLInputElement).value).toBe('15');
    expect(screen.getByLabelText('超预算硬熔断')).not.toBeChecked();

    // Tier routing strictly OFF by default, skip_if_tools_used checked by default, warning note & accurate hints visible
    expect(screen.getByLabelText('启用复杂度自动降级小模型')).not.toBeChecked();
    expect(screen.getByLabelText('包含工具调用时跳过降级')).toBeChecked();
    expect(section).toHaveTextContent('对话包含工具调用记录或强制 tool_choice 时跳过降级');
    expect(section).toHaveTextContent('需与当前上游同源，绝不跨源转发 API Key');
    expect((screen.getByLabelText('复杂度降级最大输入 Token') as HTMLInputElement).value).toBe('1200');
    expect(screen.getByTestId('tier-routing-warning')).toHaveTextContent(
      '默认关闭：仅当显式启用且请求为低复杂度短轮次（无工具链循环）时自动分流至快模型，绝不静默替换主力模型',
    );

    // Header CTA row allows mobile wrapping without horizontal overflow
    const saveActionRow = screen.getByRole('button', { name: '保存并立即生效' }).parentElement as HTMLElement;
    expect(saveActionRow.className).toContain('min-w-0');
    expect(saveActionRow.className).toContain('max-w-full');
    expect(saveActionRow.className).toContain('sm:shrink-0');

    // Recent alerts flat list rendered
    const alertsBox = screen.getByTestId('guardrails-recent-alerts');
    const alertRows = within(alertsBox).getAllByTestId('guardrail-alert-row');
    expect(alertRows).toHaveLength(2);
    expect(alertRows[0]).toHaveTextContent('死循环检测');
    expect(alertRows[0]).toHaveTextContent('重复 5 次');
    expect(alertRows[1]).toHaveTextContent('已硬熔断 429');
    expect(alertRows[1]).toHaveTextContent('$2.51 / $2.50');

    // Zero capsules inside section
    expect(section.innerHTML).not.toContain('rounded-full');
  });

  it('validates ranges and saves guardrails + opt-in tier routing via POST /api/guardrails with inline and toast feedback', async () => {
    vi.spyOn(apiClient, 'getGuardrails').mockResolvedValueOnce({
      ...BASE_STATUS,
      alerts_total: 0,
      recent_alerts: [],
    });

    const updateSpy = vi.spyOn(apiClient, 'updateGuardrails').mockResolvedValueOnce({
      guardrails: {
        loop_detection_enabled: true,
        loop_threshold: 8,
        loop_window_seconds: 600,
        loop_hard_stop: true,
        hourly_budget_usd: 5,
        daily_budget_usd: 30,
        budget_hard_stop: true,
      },
      tier_routing: {
        enabled: true,
        fast_model: 'gpt-4o-mini',
        fast_upstream_url: 'https://api.openai.com/v1',
        max_prompt_tokens: 1600,
        skip_if_tools_used: true,
      },
      hourly_spend_usd: 0.425,
      daily_spend_usd: 3.12,
      alerts_total: 0,
      recent_alerts: [],
    });

    const onRefreshHealth = vi.fn();
    render(
      <ToastProvider>
        <GuardrailsAndTierSection isOffline={false} onRefreshHealth={onRefreshHealth} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect((screen.getByLabelText('死循环触发阈值') as HTMLInputElement).value).toBe('5');
    });

    // Empty recent_alerts hides alerts list
    expect(screen.queryByTestId('guardrails-recent-alerts')).not.toBeInTheDocument();

    // Out-of-range loop_threshold & missing fast_model when tier enabled blocks POST
    fireEvent.change(screen.getByLabelText('死循环触发阈值'), { target: { value: '25' } });
    fireEvent.click(screen.getByLabelText('启用复杂度自动降级小模型'));
    fireEvent.click(screen.getByRole('button', { name: '保存并立即生效' }));

    expect(updateSpy).not.toHaveBeenCalled();
    expect(screen.getByTestId('guardrails-loop-threshold-error')).toHaveTextContent('2–20');
    expect(screen.getByTestId('tier-fast-model-error')).toHaveTextContent('fast_model');
    expect(screen.getByTestId('guardrails-status-banner')).toHaveTextContent('2–20');

    // Fix inputs to valid values
    fireEvent.change(screen.getByLabelText('死循环触发阈值'), { target: { value: '8' } });
    fireEvent.change(screen.getByLabelText('死循环检测窗口（秒）'), { target: { value: '600' } });
    fireEvent.click(screen.getByLabelText('死循环硬熔断'));
    fireEvent.change(screen.getByLabelText('每小时美元预算上限'), { target: { value: '5' } });
    fireEvent.change(screen.getByLabelText('每日美元预算上限'), { target: { value: '30' } });
    fireEvent.click(screen.getByLabelText('超预算硬熔断'));
    fireEvent.change(screen.getByLabelText('快模型名称'), { target: { value: 'gpt-4o-mini' } });
    fireEvent.change(screen.getByLabelText('快模型上游 URL'), {
      target: { value: 'https://api.openai.com/v1' },
    });
    fireEvent.change(screen.getByLabelText('复杂度降级最大输入 Token'), { target: { value: '1600' } });

    fireEvent.click(screen.getByRole('button', { name: '保存并立即生效' }));

    await waitFor(() => {
      expect(updateSpy).toHaveBeenCalledWith({
        guardrails: {
          loop_detection_enabled: true,
          loop_threshold: 8,
          loop_window_seconds: 600,
          loop_hard_stop: true,
          hourly_budget_usd: 5,
          daily_budget_usd: 30,
          budget_hard_stop: true,
        },
        tier_routing: {
          enabled: true,
          fast_model: 'gpt-4o-mini',
          fast_upstream_url: 'https://api.openai.com/v1',
          max_prompt_tokens: 1600,
          skip_if_tools_used: true,
        },
      });
    });

    await waitFor(() => {
      expect(screen.getByTestId('guardrails-status-banner')).toHaveTextContent('已保存并立即生效');
      expect(screen.getByText('护栏与降级策略已生效')).toBeInTheDocument();
      expect(onRefreshHealth).toHaveBeenCalledTimes(1);
    });
  });

  it('clears recent alerts via POST /api/guardrails { action: "reset_alerts" } without losing unsaved edits', async () => {
    vi.spyOn(apiClient, 'getGuardrails').mockResolvedValueOnce(BASE_STATUS);
    const updateSpy = vi.spyOn(apiClient, 'updateGuardrails').mockResolvedValueOnce({
      ...BASE_STATUS,
      alerts_total: 0,
      recent_alerts: [],
    });

    render(
      <ToastProvider>
        <GuardrailsAndTierSection isOffline={false} />
      </ToastProvider>,
    );

    await screen.findByTestId('guardrails-recent-alerts');

    // Make an unsaved edit before clicking reset alerts
    fireEvent.change(screen.getByLabelText('快模型名称'), { target: { value: 'claude-haiku-4-5' } });
    fireEvent.click(screen.getByRole('button', { name: '清空告警' }));

    await waitFor(() => {
      expect(updateSpy).toHaveBeenCalledWith({ action: 'reset_alerts' });
      expect(screen.queryByTestId('guardrails-recent-alerts')).not.toBeInTheDocument();
      expect(screen.getByTestId('guardrails-alerts-total')).toHaveTextContent('0 条');
    });

    // Unsaved draft edit preserved
    expect((screen.getByLabelText('快模型名称') as HTMLInputElement).value).toBe('claude-haiku-4-5');
    expect(screen.getByTestId('guardrails-status-banner')).toHaveTextContent('已清空护栏告警记录');
  });
});
