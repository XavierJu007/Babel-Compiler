import { useCallback, useEffect, useRef, useState } from 'react';
import { AlertTriangle, BookOpen, RefreshCw } from 'lucide-react';
import { apiClient } from '../api/client';
import type { DomainEntry, DomainPack, DomainSymbol, DomainsResponse } from '../api/types';
import DomainPackEditor, { type DomainScope } from '../components/domains/DomainPackEditor';
import DomainPackRail from '../components/domains/DomainPackRail';
import Button from '../components/ui/Button';
import ConfirmDialog from '../components/ui/ConfirmDialog';
import EmptyState from '../components/ui/EmptyState';
import StatusTag from '../components/ui/StatusTag';
import { useToast } from '../components/ui/ToastProvider';
import type { ViewProps } from './ProxyView';

type PendingDomainConfirm =
  | { kind: 'discard'; action: { type: 'select'; name: string } | { type: 'new' } | { type: 'reload' } }
  | { kind: 'delete'; targetName: string; targetScope: DomainScope };

function clonePack(pack: DomainPack): DomainPack {
  return JSON.parse(JSON.stringify(pack)) as DomainPack;
}

function createBlankEntry(id = 'entry-1'): DomainEntry {
  return {
    id,
    canonical: '',
    aliases: [],
    triggers: [],
    use_when: [],
    preserve: [],
    do_not_merge_with: [],
    symbols: [],
    examples: [],
  };
}

function validateDraft(pack: DomainPack, publicSymbols: DomainSymbol[]): string | null {
  if (!/^[a-z][a-z0-9_-]{0,63}$/.test(pack.name.trim())) {
    return '领域标识须以小写字母开头，仅包含小写字母、数字、下划线或连字符。';
  }
  if (!pack.label.trim()) {
    return '请填写领域显示名称。';
  }
  if (!Number.isSafeInteger(pack.version) || pack.version < 1) {
    return '词典版本必须为正整数。';
  }
  if (!pack.entries.length) {
    return '领域至少需要保留一个词条。';
  }

  const seenIds = new Set<string>();
  for (const entry of pack.entries) {
    const id = entry.id.trim();
    if (!id || seenIds.has(id)) {
      return `词条标识不能为空或重复（${id || '空'}）。`;
    }
    seenIds.add(id);
    if (!entry.canonical.trim()) {
      return `词条 ${id} 缺少标准术语名称。`;
    }
    if (!entry.use_when || entry.use_when.length === 0) {
      return `词条 ${id} 至少需要填写一条适用条件。`;
    }
    for (const sym of entry.symbols ?? []) {
      if (!sym.symbol.trim() || !sym.meaning.trim()) {
        return `词条 ${id} 的公共符号和含义都必须填写。`;
      }
      if (!publicSymbols.some((known) => known.symbol === sym.symbol && known.meaning === sym.meaning)) {
        return `词条 ${id} 引用了未受支持的符号 ${sym.symbol}。`;
      }
    }
    for (const ex of entry.examples ?? []) {
      if (!ex.input.trim() || !ex.output.trim()) {
        return `词条 ${id} 的示例输入与输出都必须填写。`;
      }
    }
  }
  return null;
}

export default function DomainsView({ authRevision }: ViewProps) {
  const { pushToast } = useToast();
  const [packs, setPacks] = useState<DomainPack[]>([]);
  const [publicSymbols, setPublicSymbols] = useState<DomainSymbol[]>([]);
  const [backendWarning, setBackendWarning] = useState('');
  const [statusMessage, setStatusMessage] = useState<{ tone: 'ok' | 'error' | 'info'; text: string } | null>(null);

  const [loading, setLoading] = useState(false);
  const [mutating, setMutating] = useState(false);
  const [searchQuery, setSearchQuery] = useState('');

  const [draft, setDraft] = useState<DomainPack | null>(null);
  const [editingOriginName, setEditingOriginName] = useState('');
  const [originSource, setOriginSource] = useState<string | undefined>(undefined);
  const [scope, setScope] = useState<DomainScope>('global');
  const [entryIndex, setEntryIndex] = useState(0);
  const [dirty, setDirty] = useState(false);
  const [isCopyDraft, setIsCopyDraft] = useState(false);
  const [pendingConfirm, setPendingConfirm] = useState<PendingDomainConfirm | null>(null);

  const domainLoadSeqRef = useRef(0);
  const draftRef = useRef<DomainPack | null>(null);
  const dirtyRef = useRef(false);
  const mutatingRef = useRef(false);
  const pendingConfirmRef = useRef<PendingDomainConfirm | null>(null);
  const editingOriginNameRef = useRef('');

  draftRef.current = draft;
  dirtyRef.current = dirty;
  mutatingRef.current = mutating;
  pendingConfirmRef.current = pendingConfirm;
  editingOriginNameRef.current = editingOriginName;

  const selectPackIntoEditor = useCallback((pack: DomainPack, originName = pack.name) => {
    setDraft(clonePack(pack));
    setEditingOriginName(originName);
    setOriginSource(pack.source);
    setScope(pack.source === 'workspace' ? 'workspace' : 'global');
    setEntryIndex(0);
    setDirty(false);
    setIsCopyDraft(false);
  }, []);

  const applyDomainsResponse = useCallback(
    (resp: DomainsResponse, preferredName?: string, forceAutoSelect = false) => {
      const nextPacks = Array.isArray(resp.domains) ? resp.domains : [];
      const nextSymbols = Array.isArray(resp.public_symbols) ? resp.public_symbols : [];
      setPacks(nextPacks);
      setPublicSymbols(nextSymbols);
      setBackendWarning(resp.warning ? String(resp.warning) : '');

      if (nextPacks.length === 0) {
        if (!dirtyRef.current || forceAutoSelect) {
          setDraft(null);
          setEditingOriginName('');
          setOriginSource(undefined);
          setDirty(false);
        }
        return;
      }

      if (!dirtyRef.current || forceAutoSelect || !draftRef.current) {
        const targetName = preferredName || editingOriginNameRef.current;
        const target = nextPacks.find((item) => item.name === targetName) || nextPacks[0];
        if (target) {
          selectPackIntoEditor(target, target.name);
        }
      }
    },
    [selectPackIntoEditor],
  );

  const loadDomains = useCallback(
    async (preferredName?: string) => {
      const seq = ++domainLoadSeqRef.current;
      setLoading(true);
      try {
        const resp = await apiClient.getDomains();
        if (seq !== domainLoadSeqRef.current) return;
        applyDomainsResponse(resp, preferredName, !draftRef.current);
      } catch (err) {
        if (seq !== domainLoadSeqRef.current) return;
        const msg = err instanceof Error ? err.message : '加载领域词典失败';
        setStatusMessage({ tone: 'error', text: msg });
        pushToast({ tone: 'error', title: '加载领域词典失败', description: msg });
      } finally {
        if (seq === domainLoadSeqRef.current) {
          setLoading(false);
        }
      }
    },
    [applyDomainsResponse, pushToast],
  );

  useEffect(() => {
    void loadDomains();
  }, [loadDomains, authRevision]);

  const executeSelectPack = useCallback(
    (name: string) => {
      const pack = packs.find((item) => item.name === name);
      if (!pack) return;
      setStatusMessage(null);
      selectPackIntoEditor(pack, pack.name);
    },
    [packs, selectPackIntoEditor],
  );

  const executeNewPack = useCallback(() => {
    setStatusMessage(null);
    setDraft({
      schema_version: 1,
      name: '',
      label: '',
      version: 1,
      entries: [createBlankEntry('entry-1')],
    });
    setEditingOriginName('');
    setOriginSource(undefined);
    setScope('global');
    setEntryIndex(0);
    setDirty(true);
    setIsCopyDraft(false);
    pushToast({ tone: 'info', title: '已创建新领域草稿', description: '请填写领域标识、名称与至少一个词条。' });
  }, [pushToast]);

  const executeReloadFromDisk = useCallback(async () => {
    const seq = ++domainLoadSeqRef.current;
    setMutating(true);
    setStatusMessage({ tone: 'info', text: '正在从磁盘重载领域库…' });
    try {
      const resp = await apiClient.mutateDomain({ action: 'reload' });
      if (seq !== domainLoadSeqRef.current) return;
      applyDomainsResponse(resp, editingOriginNameRef.current, true);
      setStatusMessage({ tone: 'ok', text: '领域库已从磁盘重载。' });
      pushToast({ tone: 'ok', title: '领域库已从磁盘重载', description: `共加载 ${resp.domains?.length ?? 0} 个词包` });
    } catch (err) {
      if (seq !== domainLoadSeqRef.current) return;
      const msg = err instanceof Error ? err.message : '未知错误';
      setStatusMessage({ tone: 'error', text: `重载失败：${msg}` });
      pushToast({ tone: 'error', title: '磁盘重载失败', description: msg });
    } finally {
      setMutating(false);
    }
  }, [applyDomainsResponse, pushToast]);

  const handleSelectPack = (name: string) => {
    if (mutating) return;
    if (name === editingOriginName && !dirty) return;
    if (dirtyRef.current) {
      setPendingConfirm({ kind: 'discard', action: { type: 'select', name } });
      return;
    }
    executeSelectPack(name);
  };

  const handleNewPack = () => {
    if (mutating) return;
    if (dirtyRef.current) {
      setPendingConfirm({ kind: 'discard', action: { type: 'new' } });
      return;
    }
    executeNewPack();
  };

  const handleCopyPack = () => {
    if (!draft || mutating) return;
    const copied = clonePack(draft);
    const base = /^[a-z][a-z0-9_-]*$/.test(copied.name.trim()) ? copied.name.trim() : 'custom-domain';
    let candidateName = `${base}-copy`;
    let idx = 2;
    while (packs.some((p) => p.name === candidateName)) {
      candidateName = `${base}-copy-${idx++}`;
    }
    copied.name = candidateName.slice(0, 64);
    copied.label = `${copied.label || base}（副本）`;
    copied.version = 1;
    delete copied.source;
    delete copied.file_path;

    setDraft(copied);
    setEditingOriginName('');
    setOriginSource(undefined);
    setEntryIndex(0);
    setDirty(true);
    setIsCopyDraft(true);
    const msg = '已生成新副本草稿，请确认领域标识与保存位置后保存。';
    setStatusMessage({ tone: 'info', text: msg });
    pushToast({ tone: 'info', title: `已生成副本草稿 [${copied.name}]`, description: msg });
  };

  const handleReloadFromDisk = () => {
    if (mutating) return;
    if (dirtyRef.current) {
      setPendingConfirm({ kind: 'discard', action: { type: 'reload' } });
      return;
    }
    void executeReloadFromDisk();
  };

  const handleSavePack = useCallback(async () => {
    if (!draft || mutating) return;
    const validationErr = validateDraft(draft, publicSymbols);
    if (validationErr) {
      setStatusMessage({ tone: 'error', text: validationErr });
      pushToast({ tone: 'error', title: '词典校验未通过', description: validationErr });
      return;
    }
    if (isCopyDraft && packs.some((p) => p.name === draft.name.trim())) {
      const dupMsg = '复制的新词典须使用未占用的领域标识。';
      setStatusMessage({ tone: 'error', text: dupMsg });
      pushToast({ tone: 'error', title: '领域标识冲突', description: dupMsg });
      return;
    }

    const payloadPack: DomainPack = {
      schema_version: draft.schema_version || 1,
      name: draft.name.trim(),
      label: draft.label.trim(),
      version: draft.version,
      entries: draft.entries,
    };

    const seq = ++domainLoadSeqRef.current;
    setMutating(true);
    setStatusMessage({ tone: 'info', text: '正在保存领域词典…' });
    try {
      const resp = await apiClient.mutateDomain({
        action: 'save',
        scope,
        domain: payloadPack,
      });
      if (seq !== domainLoadSeqRef.current) return;
      applyDomainsResponse(resp, payloadPack.name, true);
      setStatusMessage({ tone: 'ok', text: `领域 [${payloadPack.name}] 已保存并加载。` });
      pushToast({
        tone: 'ok',
        title: `领域 [${payloadPack.name}] 已保存`,
        description: `作用域：${scope === 'workspace' ? '工作区 (domains/)' : '全局 (~/.babel_domains)'}`,
      });
    } catch (err) {
      if (seq !== domainLoadSeqRef.current) return;
      const msg = err instanceof Error ? err.message : '未知错误';
      setStatusMessage({ tone: 'error', text: `保存失败：${msg}` });
      pushToast({ tone: 'error', title: '保存领域词典失败', description: msg });
    } finally {
      setMutating(false);
    }
  }, [applyDomainsResponse, draft, isCopyDraft, mutating, packs, publicSymbols, pushToast, scope]);

  const canDeleteOverlay = Boolean(
    draft &&
      editingOriginName &&
      draft.name.trim() === editingOriginName &&
      packs.some((p) => p.name === editingOriginName && p.source === scope),
  );

  const executeDeletePack = useCallback(
    async (targetName: string, targetScope: DomainScope) => {
      const seq = ++domainLoadSeqRef.current;
      setMutating(true);
      try {
        const resp = await apiClient.mutateDomain({
          action: 'delete',
          scope: targetScope,
          name: targetName,
        });
        if (seq !== domainLoadSeqRef.current) return;
        applyDomainsResponse(resp, targetName, true);
        const scopeLabel = targetScope === 'workspace' ? '工作区' : '全局';
        setStatusMessage({ tone: 'ok', text: `已删除 [${targetName}] 的${scopeLabel}覆盖。` });
        pushToast({ tone: 'ok', title: `已删除 [${targetName}] 的${scopeLabel}覆盖` });
      } catch (err) {
        if (seq !== domainLoadSeqRef.current) return;
        const msg = err instanceof Error ? err.message : '未知错误';
        setStatusMessage({ tone: 'error', text: `删除失败：${msg}` });
        pushToast({ tone: 'error', title: '删除领域覆盖失败', description: msg });
      } finally {
        setMutating(false);
      }
    },
    [applyDomainsResponse, pushToast],
  );

  const handleDeletePack = () => {
    if (!canDeleteOverlay || mutating) return;
    setPendingConfirm({ kind: 'delete', targetName: editingOriginName, targetScope: scope });
  };

  useEffect(() => {
    if (typeof window === 'undefined') return undefined;
    const onKeyDown = (event: KeyboardEvent) => {
      if (!(event.metaKey || event.ctrlKey) || event.key.toLowerCase() !== 's') return;
      if (!draftRef.current || mutatingRef.current || pendingConfirmRef.current) return;
      event.preventDefault();
      void handleSavePack();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [handleSavePack]);

  const handleUpdateDraft = (updater: (prev: DomainPack) => DomainPack) => {
    setDraft((prev) => (prev ? updater(prev) : prev));
    setDirty(true);
  };

  const handleAddEntry = () => {
    if (!draft || mutating) return;
    if (draft.entries.length >= 128) {
      const limitMsg = '单个领域最多包含 128 个词条。';
      setStatusMessage({ tone: 'error', text: limitMsg });
      pushToast({ tone: 'error', title: '词条数量已达上限', description: limitMsg });
      return;
    }
    let idx = draft.entries.length + 1;
    while (draft.entries.some((item) => item.id === `entry-${idx}`)) idx++;
    const nextEntry = createBlankEntry(`entry-${idx}`);
    setDraft((prev) => (prev ? { ...prev, entries: [...prev.entries, nextEntry] } : prev));
    setEntryIndex(draft.entries.length);
    setDirty(true);
  };

  const handleDeleteEntry = () => {
    if (!draft || mutating || draft.entries.length <= 1) return;
    const nextEntries = draft.entries.filter((_, idx) => idx !== entryIndex);
    setDraft((prev) => (prev ? { ...prev, entries: nextEntries } : prev));
    setEntryIndex((prev) => Math.min(prev, nextEntries.length - 1));
    setDirty(true);
  };

  const handleConfirmDialog = async () => {
    const current = pendingConfirm;
    if (!current) return;
    if (current.kind === 'discard') {
      setPendingConfirm(null);
      if (current.action.type === 'select') {
        executeSelectPack(current.action.name);
      } else if (current.action.type === 'new') {
        executeNewPack();
      } else if (current.action.type === 'reload') {
        await executeReloadFromDisk();
      }
      return;
    }
    try {
      await executeDeletePack(current.targetName, current.targetScope);
    } finally {
      setPendingConfirm(null);
    }
  };

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-xl font-semibold text-[var(--text-primary)]">领域词典库</h1>
          <p className="m-0 mt-0.5 text-[13px] text-[var(--text-muted)]">
            管理内置、全局（~/.babel_domains）与工作区（domains/）专业术语词包
          </p>
        </div>
        <div className="flex items-center gap-2">
          <StatusTag tone="neutral" label="schema_version 1" />
          <Button
            size="sm"
            variant="secondary"
            loading={mutating}
            disabled={mutating || loading}
            onClick={() => void handleReloadFromDisk()}
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
            <span>从磁盘重载</span>
          </Button>
        </div>
      </div>

      {backendWarning && (
        <div
          role="alert"
          className="flex items-start gap-2 rounded-[4px] border border-[var(--status-warn)] bg-[var(--status-warn-tint)] px-3 py-2 text-xs text-[var(--status-warn)]"
        >
          <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
          <div className="whitespace-pre-wrap break-words">{backendWarning}</div>
        </div>
      )}

      {statusMessage && (
        <div
          role="status"
          aria-live="polite"
          className={[
            'rounded-[4px] border px-3 py-2 text-xs',
            statusMessage.tone === 'error'
              ? 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
              : statusMessage.tone === 'ok'
                ? 'border-[var(--status-ok)] bg-[var(--status-ok-tint)] text-[var(--status-ok)]'
                : 'border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-secondary)]',
          ].join(' ')}
        >
          {statusMessage.text}
        </div>
      )}

      <div className="flex flex-col gap-4 lg:flex-row lg:items-start">
        <DomainPackRail
          packs={packs}
          selectedName={editingOriginName}
          searchQuery={searchQuery}
          loading={loading}
          busy={mutating}
          onSearchChange={setSearchQuery}
          onSelectPack={handleSelectPack}
          onNewPack={handleNewPack}
        />

        {draft ? (
          <DomainPackEditor
            draft={draft}
            editingOriginName={editingOriginName}
            originSource={originSource}
            scope={scope}
            entryIndex={entryIndex}
            dirty={dirty}
            busy={mutating}
            isCopy={isCopyDraft}
            publicSymbols={publicSymbols}
            canDeleteOverlay={canDeleteOverlay}
            onScopeChange={setScope}
            onEntryIndexChange={setEntryIndex}
            onUpdateDraft={handleUpdateDraft}
            onAddEntry={handleAddEntry}
            onDeleteEntry={handleDeleteEntry}
            onCopyPack={handleCopyPack}
            onSavePack={() => void handleSavePack()}
            onDeletePack={handleDeletePack}
          />
        ) : (
          <div className="flex-1">
            <EmptyState
              variant="panel"
              icon={<BookOpen className="h-6 w-6" aria-hidden="true" />}
              title="未选择领域词包"
              description="从左侧目录选择一个词包查看或覆盖，或点击「新建」创建新的领域词典。"
              action={
                <Button size="sm" variant="primary" onClick={handleNewPack}>
                  新建领域词典
                </Button>
              }
            />
          </div>
        )}
      </div>

      <ConfirmDialog
        open={pendingConfirm !== null}
        title={
          pendingConfirm?.kind === 'delete'
            ? `删除 [${pendingConfirm.targetName}] 的${pendingConfirm.targetScope === 'workspace' ? '工作区' : '全局'}覆盖？`
            : '放弃未保存的领域修改？'
        }
        description={
          pendingConfirm?.kind === 'delete'
            ? '删除该作用域覆盖文件后，下层同名领域将自动恢复生效；未保存的草稿修改将一并放弃。'
            : '当前领域词典存在未保存的修改。继续操作将丢失这些修改。'
        }
        confirmLabel={pendingConfirm?.kind === 'delete' ? '确认删除' : '放弃并继续'}
        cancelLabel={pendingConfirm?.kind === 'delete' ? '取消' : '保留编辑'}
        variant="danger"
        loading={pendingConfirm?.kind === 'delete' ? mutating : false}
        onConfirm={() => void handleConfirmDialog()}
        onCancel={() => {
          if (!mutating) setPendingConfirm(null);
        }}
      />
    </section>
  );
}
