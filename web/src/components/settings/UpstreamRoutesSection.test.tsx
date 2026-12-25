import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../../api/client';
import {
  routeDraftToInput,
  safeRouteToDraft,
  type UpstreamRouteDraft,
} from '../../features/settings/useSettingsDraft';
import UpstreamRoutesSection from './UpstreamRoutesSection';

describe('UpstreamRoutesSection', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('adds a route with primary target, ordered fallbacks, optional env api_key, model_rewrite, and validates URLs', () => {
    const onChangeRoutes = vi.fn();

    render(
      <UpstreamRoutesSection
        routes={[]}
        profileName="main"
        isOffline={false}
        isSubmitting={false}
        onChangeRoutes={onChangeRoutes}
      />,
    );

    const section = screen.getByTestId('upstream-routes-section');
    expect(within(section).getByRole('heading', { level: 2, name: '多上游智能路由与故障切换' }).className).toContain(
      'text-balance',
    );
    expect(within(section).getByTestId('upstream-routes-empty')).toBeInTheDocument();

    fireEvent.click(within(section).getByRole('button', { name: '添加路由' }));
    const editor = within(section).getByTestId('upstream-route-editor');
    expect(editor).toHaveTextContent(
      '留空透传客户端自带 Key；Web 仅保存脱敏明文 Key，如需新建 env:VAR 环境变量引用请使用 CLI（babel route add --api-key env:VAR），绝不借用编译模型 Key',
    );

    // Validation catches missing required fields
    fireEvent.click(within(editor).getByRole('button', { name: '确认路由草稿' }));
    expect(within(editor).getByTestId('upstream-route-editor-error')).toHaveTextContent('请填写路由名称');

    fireEvent.change(within(editor).getByLabelText('路由名称'), { target: { value: 'Claude 主备线' } });
    fireEvent.change(within(editor).getByLabelText('匹配协议'), { target: { value: 'anthropic' } });
    fireEvent.change(within(editor).getByLabelText('模型匹配模式'), { target: { value: 'claude-*' } });
    fireEvent.change(within(editor).getByLabelText('主上游 URL'), {
      target: { value: 'https://api.anthropic.com' },
    });
    fireEvent.change(within(editor).getByLabelText('主上游目标模型改写'), {
      target: { value: 'claude-sonnet-4-20250514' },
    });

    // Add 2 ordered fallbacks
    fireEvent.click(within(editor).getByRole('button', { name: '添加备线' }));
    fireEvent.click(within(editor).getByRole('button', { name: '添加备线' }));
    expect(within(editor).getAllByTestId('route-fallback-editor-row')).toHaveLength(2);

    fireEvent.change(within(editor).getByLabelText('备线 #1 URL'), {
      target: { value: 'https://openrouter.ai/api/v1' },
    });
    fireEvent.change(within(editor).getByLabelText('备线 #1 模型改写'), {
      target: { value: 'anthropic/claude-sonnet-4' },
    });
    fireEvent.change(within(editor).getByLabelText('备线 #1 API Key'), {
      target: { value: 'env:OPENROUTER_API_KEY' },
    });

    fireEvent.change(within(editor).getByLabelText('备线 #2 URL'), {
      target: { value: 'https://relay-backup.example.com' },
    });

    fireEvent.click(within(editor).getByRole('button', { name: '确认路由草稿' }));

    expect(onChangeRoutes).toHaveBeenCalledTimes(1);
    const savedRoutes = onChangeRoutes.mock.calls[0][0] as UpstreamRouteDraft[];
    expect(savedRoutes).toHaveLength(1);
    expect(savedRoutes[0].name).toBe('Claude 主备线');
    expect(savedRoutes[0].protocol).toBe('anthropic');
    expect(savedRoutes[0].modelPattern).toBe('claude-*');
    expect(savedRoutes[0].primary.url).toBe('https://api.anthropic.com');
    expect(savedRoutes[0].primary.modelRewrite).toBe('claude-sonnet-4-20250514');
    expect(savedRoutes[0].fallbacks).toHaveLength(2);
    expect(savedRoutes[0].fallbacks[0].apiKeyInput).toBe('env:OPENROUTER_API_KEY');
  });

  it('preserves existing saved route keys via keep_existing_api_key and supports explicit clear_api_key, toggle, edit, and delete', () => {
    const hydratedRoute = safeRouteToDraft({
      id: 'r-claude',
      name: 'Claude 路由',
      protocol: 'anthropic',
      model_pattern: 'claude-*',
      enabled: true,
      primary: {
        url: 'https://relay-a.example.com/v1/messages/very/long/path',
        api_key_configured: true,
        api_key_masked: 'sk-***8888',
        api_key_source: 'inline',
      },
      fallbacks: [
        {
          url: 'https://relay-b.example.com',
          api_key_configured: true,
          api_key_source: 'env',
          api_key_env_ref: 'env:BACKUP_KEY',
        },
      ],
    });

    // Unmodified serialization preserves both keys with keep_existing_api_key: true
    expect(routeDraftToInput(hydratedRoute)).toEqual({
      id: 'r-claude',
      name: 'Claude 路由',
      protocol: 'anthropic',
      model_pattern: 'claude-*',
      enabled: true,
      primary: {
        url: 'https://relay-a.example.com/v1/messages/very/long/path',
        keep_existing_api_key: true,
      },
      fallbacks: [
        {
          url: 'https://relay-b.example.com',
          keep_existing_api_key: true,
        },
      ],
    });

    const onChangeRoutes = vi.fn();
    render(
      <UpstreamRoutesSection
        routes={[hydratedRoute]}
        profileName="main"
        isOffline={false}
        isSubmitting={false}
        onChangeRoutes={onChangeRoutes}
      />,
    );

    const row = screen.getByTestId('upstream-route-row');
    expect(row).toHaveTextContent('Claude 路由');
    expect(row).toHaveTextContent('备线 1 条');
    const urlEl = within(row).getByText('https://relay-a.example.com/v1/messages/very/long/path');
    expect(urlEl.className).toContain('break-all');
    expect(urlEl.className).toContain('min-w-0');

    // Toggle enable off
    fireEvent.click(within(row).getByLabelText('启用路由 Claude 路由'));
    expect(onChangeRoutes).toHaveBeenLastCalledWith([expect.objectContaining({ id: 'r-claude', enabled: false })]);

    // Open edit and mark primary saved key cleared
    fireEvent.click(within(row).getByRole('button', { name: '编辑路由 Claude 路由' }));
    const editor = screen.getByTestId('upstream-route-editor');
    const clearButtons = within(editor).getAllByRole('button', { name: '清除已存 Key' });
    fireEvent.click(clearButtons[0]);
    fireEvent.click(within(editor).getByRole('button', { name: '确认路由草稿' }));

    const editedRoutes = onChangeRoutes.mock.calls[1][0] as UpstreamRouteDraft[];
    expect(routeDraftToInput(editedRoutes[0]).primary).toEqual({
      url: 'https://relay-a.example.com/v1/messages/very/long/path',
      clear_api_key: true,
      keep_existing_api_key: false,
    });

    // Delete route
    fireEvent.click(within(row).getByRole('button', { name: '删除路由 Claude 路由' }));
    expect(onChangeRoutes).toHaveBeenLastCalledWith([]);
  });

  it('calls POST /api/routes/test via inline simulator and previews ordered primary/fallback chain', async () => {
    const testRoutesSpy = vi.spyOn(apiClient, 'testRoutes').mockResolvedValueOnce({
      matched: true,
      route_id: 'r-gpt5',
      route_name: 'GPT-5 容灾线',
      candidates: [
        {
          url: 'https://api.openai.com/v1',
          auth_mode: 'client_passthrough',
          role: 'primary',
        },
        {
          url: 'https://azure-backup.example.com/openai/v1',
          model_rewrite: 'gpt-5-deploy',
          auth_mode: 'route_env',
          role: 'fallback',
        },
      ],
    });

    const route = safeRouteToDraft({
      id: 'r-gpt5',
      name: 'GPT-5 容灾线',
      protocol: 'openai',
      model_pattern: 'gpt-5*',
      enabled: true,
      primary: { url: 'https://api.openai.com/v1' },
      fallbacks: [
        {
          url: 'https://azure-backup.example.com/openai/v1',
          model_rewrite: 'gpt-5-deploy',
          api_key_configured: true,
          api_key_source: 'env',
          api_key_env_ref: 'env:AZURE_KEY',
        },
      ],
    });

    render(
      <UpstreamRoutesSection
        routes={[route]}
        profileName="main"
        isOffline={false}
        isSubmitting={false}
        onChangeRoutes={vi.fn()}
      />,
    );

    const tester = screen.getByTestId('route-match-tester');
    // Mobile 390px safeguards: header action row wraps cleanly, protocol label is block, model min-w sits on label not input
    const addRouteRow = screen.getByRole('button', { name: '添加路由' }).parentElement as HTMLElement;
    expect(addRouteRow.className).toContain('min-w-0');
    expect(addRouteRow.className).toContain('max-w-full');
    expect(addRouteRow.className).toContain('sm:shrink-0');
    expect(within(tester).getByText('协议').className).toContain('block');
    const modelInput = within(tester).getByLabelText('模拟测试模型名');
    expect(modelInput.className).toContain('w-full');
    expect(modelInput.className).toContain('min-w-0');
    expect(modelInput.parentElement?.className).toContain('min-w-[10rem]');

    fireEvent.change(within(tester).getByLabelText('模拟测试协议'), { target: { value: 'openai' } });
    fireEvent.change(within(tester).getByLabelText('模拟测试模型名'), { target: { value: 'gpt-5-mini' } });
    fireEvent.click(within(tester).getByRole('button', { name: '模拟路由匹配' }));

    await waitFor(() => {
      expect(testRoutesSpy).toHaveBeenCalledWith({
        protocol: 'openai',
        model: 'gpt-5-mini',
        profile: 'main',
        upstream_routes: [routeDraftToInput(route)],
      });
    });

    const result = await within(tester).findByTestId('route-test-result');
    expect(result).toHaveTextContent('命中自定义路由：GPT-5 容灾线');
    const candidates = within(result).getAllByTestId('route-test-candidate');
    expect(candidates).toHaveLength(2);
    expect(candidates[0]).toHaveTextContent('#1 主线');
    expect(candidates[0]).toHaveTextContent('https://api.openai.com/v1');
    expect(candidates[0]).toHaveTextContent('透传客户端 Key');
    expect(candidates[1]).toHaveTextContent('#2 备线');
    expect(candidates[1]).toHaveTextContent('→ gpt-5-deploy');
    expect(candidates[1]).toHaveTextContent('路由环境变量 Key');
  });

  it('configures cross-protocol target_protocol on primary and fallback targets and displays crisp non-capsule indicators in rows and simulator results', async () => {
    const onChangeRoutes = vi.fn();

    const { rerender } = render(
      <UpstreamRoutesSection
        routes={[]}
        profileName="main"
        isOffline={false}
        isSubmitting={false}
        onChangeRoutes={onChangeRoutes}
      />,
    );

    const section = screen.getByTestId('upstream-routes-section');
    fireEvent.click(within(section).getByRole('button', { name: '添加路由' }));
    const editor = within(section).getByTestId('upstream-route-editor');

    // Verify all 4 target_protocol options exist on primary select
    const primaryProtoSelect = within(editor).getByLabelText('主上游目标协议') as HTMLSelectElement;
    expect(Array.from(primaryProtoSelect.options).map((o) => [o.value, o.textContent])).toEqual([
      ['', '同协议直通（默认）'],
      ['openai', 'OpenAI Chat'],
      ['anthropic', 'Anthropic Messages'],
      ['gemini', 'Gemini'],
    ]);

    fireEvent.change(within(editor).getByLabelText('路由名称'), { target: { value: 'Claude 跨协议线' } });
    fireEvent.change(within(editor).getByLabelText('匹配协议'), { target: { value: 'anthropic' } });
    fireEvent.change(within(editor).getByLabelText('模型匹配模式'), { target: { value: 'claude-*' } });
    fireEvent.change(within(editor).getByLabelText('主上游 URL'), {
      target: { value: 'https://api.openai.com/v1' },
    });
    fireEvent.change(primaryProtoSelect, { target: { value: 'openai' } });
    fireEvent.change(within(editor).getByLabelText('主上游目标模型改写'), {
      target: { value: 'gpt-4.1' },
    });

    // Add a fallback with Gemini target_protocol
    fireEvent.click(within(editor).getByRole('button', { name: '添加备线' }));
    fireEvent.change(within(editor).getByLabelText('备线 #1 URL'), {
      target: { value: 'https://generativelanguage.googleapis.com' },
    });
    const fbProtoSelect = within(editor).getByLabelText('备线 #1 目标协议') as HTMLSelectElement;
    fireEvent.change(fbProtoSelect, { target: { value: 'gemini' } });

    fireEvent.click(within(editor).getByRole('button', { name: '确认路由草稿' }));

    expect(onChangeRoutes).toHaveBeenCalledTimes(1);
    const savedRoutes = onChangeRoutes.mock.calls[0][0] as UpstreamRouteDraft[];
    expect(savedRoutes[0].primary.targetProtocol).toBe('openai');
    expect(savedRoutes[0].fallbacks[0].targetProtocol).toBe('gemini');
    expect(routeDraftToInput(savedRoutes[0])).toEqual({
      id: 'claude',
      name: 'Claude 跨协议线',
      protocol: 'anthropic',
      model_pattern: 'claude-*',
      enabled: true,
      primary: {
        url: 'https://api.openai.com/v1',
        target_protocol: 'openai',
        model_rewrite: 'gpt-4.1',
      },
      fallbacks: [
        {
          url: 'https://generativelanguage.googleapis.com',
          target_protocol: 'gemini',
        },
      ],
    });

    // Re-render with saved cross-protocol route and verify non-capsule indicators in row
    rerender(
      <UpstreamRoutesSection
        routes={savedRoutes}
        profileName="main"
        isOffline={false}
        isSubmitting={false}
        onChangeRoutes={onChangeRoutes}
      />,
    );

    const row = screen.getByTestId('upstream-route-row');
    const primaryBadge = within(row).getByTestId('route-primary-target-protocol');
    expect(primaryBadge).toHaveTextContent('跨协议 → OpenAI');
    expect(primaryBadge.className).toContain('rounded-[4px]');
    expect(primaryBadge.className).not.toContain('rounded-full');

    const fbBadge = within(row).getByTestId('route-fallback-target-protocol');
    expect(fbBadge).toHaveTextContent('备线跨协议 → Gemini');
    expect(fbBadge.className).toContain('rounded-[4px]');
    expect(fbBadge.className).not.toContain('rounded-full');

    // Run simulator and verify target_protocol badge in candidate list
    const testRoutesSpy = vi.spyOn(apiClient, 'testRoutes').mockResolvedValueOnce({
      matched: true,
      route_id: 'claude',
      route_name: 'Claude 跨协议线',
      candidates: [
        {
          url: 'https://api.openai.com/v1',
          target_protocol: 'openai',
          model_rewrite: 'gpt-4.1',
          auth_mode: 'client_passthrough',
          role: 'primary',
        },
        {
          url: 'https://generativelanguage.googleapis.com',
          target_protocol: 'gemini',
          auth_mode: 'client_passthrough',
          role: 'fallback',
        },
      ],
    });

    const tester = screen.getByTestId('route-match-tester');
    fireEvent.click(within(tester).getByRole('button', { name: '模拟路由匹配' }));

    await waitFor(() => {
      expect(testRoutesSpy).toHaveBeenCalledTimes(1);
    });

    const result = await within(tester).findByTestId('route-test-result');
    const candidates = within(result).getAllByTestId('route-test-candidate');
    expect(candidates).toHaveLength(2);
    const candBadge0 = within(candidates[0]).getByTestId('route-test-candidate-target-protocol');
    expect(candBadge0).toHaveTextContent('跨协议 → OpenAI');
    expect(candBadge0.className).toContain('rounded-[4px]');
    expect(candBadge0.className).not.toContain('rounded-full');

    const candBadge1 = within(candidates[1]).getByTestId('route-test-candidate-target-protocol');
    expect(candBadge1).toHaveTextContent('跨协议 → Gemini');
  });
});
