    // ==================== 1. 轻量星穹尘埃氛围层 (零外链 · 无几何绘图) ====================
    let isOverdrive = false;
    (function initAstralDust() {
        const canvas = document.getElementById('bg-canvas');
        if (!canvas) return;
        const ctx = canvas.getContext('2d');
        if (!ctx) return;
        const reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)');
        let frame = 0, lastFrameTime = 0;
        let width = window.innerWidth;
        let height = window.innerHeight;

        const palette = [
            '125, 211, 252', // arcane cyan
            '196, 181, 253', // silver lavender
            '230, 199, 130', // babel champagne gold
            '224, 236, 255'  // starlight white
        ];

        const stars = Array.from({ length: 54 }, (_, i) => ({
            x: Math.random(),
            y: Math.random(),
            r: 0.7 + Math.random() * 1.35,
            vy: 0.000018 + Math.random() * 0.000042,
            vx: (Math.random() - 0.5) * 0.000022,
            phase: Math.random() * Math.PI * 2,
            twinkle: 0.0009 + Math.random() * 0.0014,
            baseAlpha: 0.14 + Math.random() * 0.34,
            color: palette[i % palette.length]
        }));

        function render(timestamp = 0) {
            frame = 0;
            if (document.hidden) return;
            const delta = lastFrameTime ? Math.min(40, timestamp - lastFrameTime) : 16.67;
            lastFrameTime = timestamp;
            ctx.clearRect(0, 0, width, height);

            const moveScale = reducedMotion.matches ? 0 : (isOverdrive ? 2.4 : 1) * (delta / 16.67);
            const alphaBoost = isOverdrive ? 1.45 : 1;

            for (let i = 0; i < stars.length; i++) {
                const s = stars[i];
                if (moveScale > 0) {
                    s.y -= s.vy * moveScale;
                    s.x += s.vx * moveScale;
                    s.phase += s.twinkle * delta * (isOverdrive ? 1.8 : 1);
                    if (s.y < -0.02) { s.y = 1.02; s.x = Math.random(); }
                    if (s.x < -0.02) s.x = 1.02;
                    if (s.x > 1.02) s.x = -0.02;
                }
                const pulse = reducedMotion.matches ? 0.85 : (0.55 + 0.45 * Math.sin(s.phase));
                const alpha = Math.min(0.82, s.baseAlpha * pulse * alphaBoost);
                const px = s.x * width;
                const py = s.y * height;

                ctx.fillStyle = `rgba(${s.color}, ${alpha.toFixed(3)})`;
                ctx.beginPath();
                ctx.arc(px, py, s.r, 0, Math.PI * 2);
                ctx.fill();
            }

            if (!reducedMotion.matches) frame = requestAnimationFrame(render);
        }

        function syncMotion() {
            cancelAnimationFrame(frame);
            frame = 0;
            lastFrameTime = 0;
            if (!document.hidden) render();
        }

        function resizeCanvas() {
            width = window.innerWidth;
            height = window.innerHeight;
            const scale = Math.min(window.devicePixelRatio || 1, 2);
            canvas.width = Math.round(width * scale);
            canvas.height = Math.round(height * scale);
            ctx.setTransform(scale, 0, 0, scale, 0, 0);
            syncMotion();
        }

        reducedMotion.addEventListener('change', syncMotion);
        document.addEventListener('visibilitychange', syncMotion);
        window.addEventListener('resize', resizeCanvas);
        resizeCanvas();
    })();

    