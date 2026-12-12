import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../api/client';
import type { DomainsResponse, HealthResponse } from '../api/types';
import DomainsView from './DomainsView';

const MOCK_HEALTH = null as HealthResponse | null;

const INITIAL_DOMAINS: DomainsResponse = {
  status: 'ok',
  count: 2,
  domains: [
    {
      schema_version: 1,
      name: 'coding-agent',
      label: '编程代理规范',
      version: 1,
      source: 'builtin',
      entries: [
        {
          id: 'verify-tests',
          canonical: '验证测试不变量',
          aliases: ['run tests'],
          triggers: ['vitest'],
          use_when: ['代码修改后需要验证时'],
          preserve: ['命令输出计数'],
          do_not_merge_with: [],
          symbols: [],
          examples: [{ input: 'Run all tests', output: 'verify(tests)' }],
        },
      ],
    },
    {
      schema_version: 1,
      name: 'security',
      label: '应用安全',
      version: 2,
      source: 'workspace',
      entries: [
        {
          id: 'redact-secrets',
          canonical: '脱敏凭据',
          aliases: [],
          triggers: ['api_key'],
          use_when: ['日志或响应包含密钥时'],
          preserve: [],
          do_not_merge_with: [],
          symbols: [],
          examples: [],
        },
      ],
    },
  ],
  public_symbols: [{ symbol: '⇒', meaning: '蕴涵' }],
  global_dir: '/tmp/global',
  workspace_dir: '/tmp/workspace',
  warning: 'bad-pack.json 解析失败',
};

describe('DomainsView', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('auto-selects first pack, surfaces warning, and prevents stale out-of-order reloads with domainLoadSeq', async () => {
    let resolveFirst!: (val: DomainsResponse) => void;
    let resolveSecond!: (val: DomainsResponse) => void;

    const firstGet = new Promise<DomainsResponse>((res) => {
      resolveFirst = res;
    });
    const secondGet = new Promise<DomainsResponse>((res) => {
      resolveSecond = res;
    });

    vi.spyOn(apiClient, 'getDomains')
      .mockReturnValueOnce(firstGet)
      .mockReturnValueOnce(secondGet);

    const { rerender } = render(<DomainsView health={MOCK_HEALTH} authRevision={0} />);

    // Trigger unlock/reload before first request settles.
    rerender(<DomainsView health={MOCK_HEALTH} authRevision={1} />);

    await act(async () => {
      resolveSecond(INITIAL_DOMAINS);
      await Promise.resolve();
    });

    await waitFor(() => {
      expect(screen.getByText('bad-pack.json 解析失败')).toBeInTheDocument();
      const firstItem = screen.getByRole('button', { name: /编程代理规范/ });
      expect(firstItem).toHaveAttribute('aria-current', 'true');
      expect((screen.getByLabelText('领域标识') as HTMLInputElement).value).toBe('coding-agent');
    });

    // Stale first response resolves later with old data -> must be ignored!
    await act(async () => {
      resolveFirst({
        ...INITIAL_DOMAINS,
        warning: 'STALE_WARNING_MUST_NOT_APPEAR',
        domains: [
          {
            schema_version: 1,
            name: 'stale-pack',
            label: '过期领域',
            version: 1,
            source: 'builtin',
            entries: [],
          },
        ],
      });
      await Promise.resolve();
    });

    expect(screen.queryByText('STALE_WARNING_MUST_NOT_APPEAR')).not.toBeInTheDocument();
    expect(screen.queryByText('过期领域')).not.toBeInTheDocument();
    expect((screen.getByLabelText('领域标识') as HTMLInputElement).value).toBe('coding-agent');
  });

  it('reuses DomainsResponse returned by 从磁盘重载 without double GET', async () => {
    const getSpy = vi.spyOn(apiClient, 'getDomains').mockResolvedValue(INITIAL_DOMAINS);
    const mutateSpy = vi.spyOn(apiClient, 'mutateDomain').mockResolvedValue({
      ...INITIAL_DOMAINS,
      domains: [
        ...INITIAL_DOMAINS.domains,
        {
          schema_version: 1,
          name: 'disk-reloaded',
          label: '磁盘新词包',
          version: 1,
          source: 'global',
          entries: [
            {
              id: 'e1',
              canonical: '磁盘词条',
              use_when: ['always'],
            },
          ],
        },
      ],
    });

    render(<DomainsView health={MOCK_HEALTH} authRevision={0} />);
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /编程代理规范/ })).toBeInTheDocument();
    });

    expect(getSpy).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole('button', { name: '从磁盘重载' }));

    await waitFor(() => {
      expect(mutateSpy).toHaveBeenCalledWith({ action: 'reload' });
      expect(screen.getByRole('button', { name: /磁盘新词包/ })).toBeInTheDocument();
    });

    // Crucial: reload MUST reuse mutateDomain response directly without a second GET!
    expect(getSpy).toHaveBeenCalledTimes(1);
  });

  it('guards unsaved edits with dirty confirmation before switching/reloading and supports entry CRUD', async () => {
    vi.spyOn(apiClient, 'getDomains').mockResolvedValue(INITIAL_DOMAINS);
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false);

    render(<DomainsView health={MOCK_HEALTH} authRevision={0} />);
    await waitFor(() => {
      expect((screen.getByLabelText('标准术语') as HTMLInputElement).value).toBe('验证测试不变量');
    });

    // Inline edit makes draft dirty
    fireEvent.change(screen.getByLabelText('标准术语'), { target: { value: '已修改但未保存的术语' } });
    expect(screen.getByText('未保存修改')).toBeInTheDocument();

    // Try switching pack -> confirm returns false -> keeps current dirty draft!
    fireEvent.click(screen.getByRole('button', { name: /应用安全/ }));
    expect(confirmSpy).toHaveBeenCalledTimes(1);
    expect((screen.getByLabelText('领域标识') as HTMLInputElement).value).toBe('coding-agent');
    expect((screen.getByLabelText('标准术语') as HTMLInputElement).value).toBe('已修改但未保存的术语');

    // Try add & delete entry inline
    fireEvent.click(screen.getByRole('button', { name: '新增词条' }));
    expect(screen.getByText('词条工作区 (2)')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '删除当前词条' }));
    expect(screen.getByText('词条工作区 (1)')).toBeInTheDocument();

    // Confirm true allows switching cleanly
    confirmSpy.mockReturnValue(true);
    fireEvent.click(screen.getByRole('button', { name: /应用安全/ }));
    expect((screen.getByLabelText('领域标识') as HTMLInputElement).value).toBe('security');
  });

  it('hides editor cleanly when no draft exists', async () => {
    vi.spyOn(apiClient, 'getDomains').mockResolvedValue({
      ...INITIAL_DOMAINS,
      count: 0,
      domains: [],
      warning: undefined,
    });

    render(<DomainsView health={MOCK_HEALTH} authRevision={0} />);
    await waitFor(() => {
      expect(screen.getByText('未选择领域词包')).toBeInTheDocument();
    });
    expect(screen.queryByLabelText('领域标识')).not.toBeInTheDocument();
  });
});
