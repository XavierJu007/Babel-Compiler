    setInterval(() => {
        if (!document.getElementById('viewProxy').classList.contains('hidden') &&
            document.getElementById('autoRefreshCheck').checked) {
            loadLogs();
        }
    }, 3000);

    document.addEventListener('keydown', event => {
        if ((event.metaKey || event.ctrlKey) && event.key === 'Enter' &&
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
        document.getElementById('domainSelectionHint').textContent = `无法加载领域库：${error.message}。可打开「领域库」重试。`;
    });
    renderCompileHistory();
    updateInputCount();
    loadInitConfig();
    initTheme();
    document.getElementById('statusEndpoint').textContent = window.location.host;
    refreshServiceStatus();
    setInterval(refreshServiceStatus, 15000);
