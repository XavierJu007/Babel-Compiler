    setInterval(() => {
        if (!document.getElementById('viewProxy').classList.contains('hidden') &&
            document.getElementById('autoRefreshCheck').checked) {
            loadLogs();
        }
    }, 3000);

    document.addEventListener('keydown', event => {
        const modal = ['configModal', 'domainModal'].map(id => document.getElementById(id))
            .find(element => !element.classList.contains('hidden'));
        if (modal) {
            if (event.key === 'Escape') {
                event.preventDefault();
                modal.id === 'configModal' ? toggleConfigModal(false) : toggleDomainModal(false);
            } else if (event.key === 'Tab') {
                const controls = [...modal.querySelectorAll('button, input, select, textarea, summary, [tabindex="0"]')]
                    .filter(element => !element.disabled && element.getClientRects().length);
                const first = controls[0], last = controls[controls.length - 1];
                if (!first) {
                    event.preventDefault();
                    modal.querySelector('.modal-box')?.focus();
                    return;
                }
                if (event.shiftKey && (document.activeElement === first || !modal.contains(document.activeElement))) {
                    event.preventDefault(); last.focus();
                } else if (!event.shiftKey && (document.activeElement === last || !modal.contains(document.activeElement))) {
                    event.preventDefault(); first.focus();
                }
            }
        } else if (event.key === 'Escape' && isZen) {
            toggleZenMode();
            document.getElementById('zenToggleBtn').focus();
        } else if ((event.metaKey || event.ctrlKey) && event.key === 'Enter' &&
            !document.getElementById('viewCompiler').classList.contains('hidden')) {
            if (event.isComposing || event.keyCode === 229) return;
            const runBtn = document.getElementById('runBtn');
            const rawInput = document.getElementById('rawInput');
            if (runBtn && !runBtn.disabled && rawInput && rawInput.value.trim()) {
                event.preventDefault();
                runCompile(false);
            }
        }
    });

    loadDomainPacks().catch(error => {
        document.getElementById('domainChoices').textContent = '领域加载失败';
        document.getElementById('domainSelectionHint').textContent = `无法加载领域库：${error.message}。可打开领域表达库重试。`;
    });
    renderCompileHistory();
    updateInputCount();
    loadInitConfig();
