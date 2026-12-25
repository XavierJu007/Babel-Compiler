import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../../api/client';
import type { ProjectRulesStatus } from '../../api/types';
import { ToastProvider } from '../ui/ToastProvider';
import ProjectRulesSection from './ProjectRulesSection';

const LOADED_RULES: ProjectRulesStatus = {
  workspace_dir: '/workspace/babel-compiler',
  rules_file: '.babelrules.json',
  rules_loaded: true,
  ignore_file: '.babelignore',
  ignore_loaded: true,
  preserve_paths: ['docs/legal/**', 'migrations/*.sql'],
  ignore_patterns: ['*.lock', 'vendor/**'],
  rules: [
    {
      name: 'preserve-specs',
      match_path: 'specs/**',
      action: 'preserve',
    },
    {
      name: 'keep-tests-raw',
      match_tool: 'read_file',
      match_path: '**/*_test.go',
      action: 'skip_distill',
    },
    {
      name: 'skeleton-generated',
      match_path: 'gen/**',
      action: 'skeleton',
    },
    {
      name: 'aggressive-ci-logs',
      match_tool: 'bash*',
      match_role: 'tool',
      action: 'aggressive',
    },
  ],
};

const EMPTY_RULES: ProjectRulesStatus = {
  workspace_dir: '/workspace/clean-repo',
  rules_loaded: false,
  ignore_loaded: false,
  preserve_paths: [],
  ignore_patterns: [],
  rules: [],
};

describe('ProjectRulesSection', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('renders loaded .babelrules.json and .babelignore status, pattern tags, and all 4 rule action badges', async () => {
    vi.spyOn(apiClient, 'getRules').mockResolvedValueOnce(LOADED_RULES);

    render(
      <ToastProvider>
        <ProjectRulesSection authRevision={0} isOffline={false} />
      </ToastProvider>,
    );

    const section = await screen.findByTestId('project-rules-section');
    await waitFor(() => {
      expect(within(section).getByTestId('project-rules-workspace-dir')).toHaveTextContent(
        '/workspace/babel-compiler',
      );
    });

    expect(section).toHaveTextContent('PROJECT RULES');
    expect(within(section).getByRole('heading', { level: 2, name: '项目级压缩规则' })).toBeInTheDocument();
    expect(within(section).getByTestId('project-rules-file-status')).toHaveTextContent('.babelrules.json 已加载');
    expect(within(section).getByTestId('project-ignore-file-status')).toHaveTextContent('.babelignore 已加载');

    const preserveTags = within(section).getAllByTestId('project-preserve-pattern');
    expect(preserveTags.map((el) => el.textContent)).toEqual(['docs/legal/**', 'migrations/*.sql']);

    const ignoreTags = within(section).getAllByTestId('project-ignore-pattern');
    expect(ignoreTags.map((el) => el.textContent)).toEqual(['*.lock', 'vendor/**']);

    const rows = within(section).getAllByTestId('project-rule-row');
    expect(rows).toHaveLength(4);

    expect(rows[0]).toHaveTextContent('preserve-specs');
    expect(rows[0]).toHaveTextContent('路径: specs/**');
    expect(within(rows[0]).getByTestId('project-rule-action-badge')).toHaveTextContent('原文保留');

    expect(rows[1]).toHaveTextContent('keep-tests-raw');
    expect(rows[1]).toHaveTextContent('路径: **/*_test.go');
    expect(rows[1]).toHaveTextContent('工具: read_file');
    expect(within(rows[1]).getByTestId('project-rule-action-badge')).toHaveTextContent('跳过蒸馏');

    expect(rows[2]).toHaveTextContent('skeleton-generated');
    expect(rows[2]).toHaveTextContent('路径: gen/**');
    expect(within(rows[2]).getByTestId('project-rule-action-badge')).toHaveTextContent('结构骨架');

    expect(rows[3]).toHaveTextContent('aggressive-ci-logs');
    expect(rows[3]).toHaveTextContent('工具: bash*');
    expect(rows[3]).toHaveTextContent('角色: tool');
    expect(within(rows[3]).getByTestId('project-rule-action-badge')).toHaveTextContent('激进折叠');
  });

  it('renders 1-click copyable babel rules init onboarding hint when no project rules exist yet', async () => {
    vi.spyOn(apiClient, 'getRules').mockResolvedValueOnce(EMPTY_RULES);
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });

    render(
      <ToastProvider>
        <ProjectRulesSection authRevision={0} isOffline={false} />
      </ToastProvider>,
    );

    const onboarding = await screen.findByTestId('project-rules-onboarding');
    expect(onboarding).toHaveTextContent('尚未配置项目级压缩规则');
    expect(within(onboarding).getByTestId('project-rules-init-cmd')).toHaveTextContent('babel rules init');

    fireEvent.click(within(onboarding).getByRole('button', { name: '复制初始化命令 babel rules init' }));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith('babel rules init');
      expect(within(onboarding).getByText('已复制')).toBeInTheDocument();
      expect(screen.getByText('已复制初始化命令')).toBeInTheDocument();
    });
  });

  it('surfaces parse errors and handles unavailable /api/rules endpoint gracefully', async () => {
    const getRulesSpy = vi
      .spyOn(apiClient, 'getRules')
      .mockRejectedValueOnce(new Error('HTTP 404'))
      .mockResolvedValueOnce({
        ...EMPTY_RULES,
        error: 'invalid JSON in .babelrules.json',
      });

    render(
      <ToastProvider>
        <ProjectRulesSection authRevision={0} isOffline={false} />
      </ToastProvider>,
    );

    const unavail = await screen.findByTestId('project-rules-unavailable');
    expect(unavail).toHaveTextContent('HTTP 404');

    fireEvent.click(within(unavail).getByRole('button', { name: '重试加载' }));
    const errBanner = await screen.findByTestId('project-rules-error');
    expect(errBanner).toHaveTextContent('invalid JSON in .babelrules.json');
    expect(getRulesSpy).toHaveBeenCalledTimes(2);
  });
});
