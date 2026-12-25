import AppKit
import CryptoKit
import Darwin
import Foundation

// MARK: - Loopback Target Normalization

struct ServeTarget: Equatable, Sendable {
    let controlAddr: String      // Strictly loopback host:port (e.g. "127.0.0.1:8080" or "[::1]:8080")
    let serveAddr: String        // Address passed to `babel serve <serveAddr>` (normalized loopback)
    let proofLookupAddrs: [String] // Candidate addresses for ~/.babel_runtime/instance-*.json lookup

    var baseURLString: String {
        "http://\(controlAddr)"
    }

    var consoleURL: URL {
        URL(string: baseURLString)!
    }

    func endpointURL(_ pathAndQuery: String) -> URL {
        URL(string: baseURLString + pathAndQuery)!
    }
}

private func parseStrictPort(_ raw: String) -> Int? {
    guard !raw.isEmpty, raw.count <= 5, raw.allSatisfy({ $0 >= "0" && $0 <= "9" }) else {
        return nil
    }
    if raw.count > 1 && raw.hasPrefix("0") {
        return nil
    }
    guard let port = Int(raw), port >= 1 && port <= 65535 else {
        return nil
    }
    return port
}

private func isStrictLoopbackIPv4(_ host: String) -> Bool {
    let parts = host.split(separator: ".", omittingEmptySubsequences: false)
    guard parts.count == 4 else { return false }
    var octets: [Int] = []
    octets.reserveCapacity(4)
    for part in parts {
        guard !part.isEmpty, part.count <= 3, part.allSatisfy({ $0 >= "0" && $0 <= "9" }) else {
            return false
        }
        if part.count > 1 && part.hasPrefix("0") {
            return false
        }
        guard let v = Int(part), v >= 0 && v <= 255 else {
            return false
        }
        octets.append(v)
    }
    return octets[0] == 127
}

func normalizeServeTarget(_ rawInput: String?) -> ServeTarget {
    let fallback = ServeTarget(
        controlAddr: "127.0.0.1:8080",
        serveAddr: "127.0.0.1:8080",
        proofLookupAddrs: ["127.0.0.1:8080"]
    )
    guard let raw = rawInput?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else {
        return fallback
    }
    // Reject URLs, credentials, paths, queries, whitespace, or control chars.
    if raw.contains("://") || raw.contains("@") || raw.contains("/") || raw.contains("?") || raw.contains("#") {
        return fallback
    }
    if raw.unicodeScalars.contains(where: { $0.value <= 0x20 || $0.value == 0x7f }) {
        return fallback
    }

    // Bracketed IPv6: [::1]:port or [::]:port
    if raw.hasPrefix("[") {
        guard let closeIdx = raw.firstIndex(of: "]") else { return fallback }
        let host = String(raw[raw.index(after: raw.startIndex)..<closeIdx]).lowercased()
        let rest = raw[raw.index(after: closeIdx)...]
        guard rest.hasPrefix(":") else { return fallback }
        let portStr = String(rest.dropFirst())
        guard let port = parseStrictPort(portStr) else { return fallback }
        if host == "::1" {
            let addr = "[::1]:\(port)"
            return ServeTarget(controlAddr: addr, serveAddr: addr, proofLookupAddrs: [addr])
        }
        if host == "::" {
            let loopback = "[::1]:\(port)"
            let wildcard = "[::]:\(port)"
            return ServeTarget(controlAddr: loopback, serveAddr: loopback, proofLookupAddrs: [loopback, wildcard])
        }
        return fallback
    }

    // Split single colon host:port
    guard let colonIdx = raw.lastIndex(of: ":") else { return fallback }
    let hostPart = String(raw[..<colonIdx]).lowercased()
    let portPart = String(raw[raw.index(after: colonIdx)...])
    if hostPart.contains(":") { return fallback }
    guard let port = parseStrictPort(portPart) else { return fallback }

    if hostPart.isEmpty || hostPart == "0.0.0.0" {
        let loopback = "127.0.0.1:\(port)"
        let wildcard = "0.0.0.0:\(port)"
        return ServeTarget(controlAddr: loopback, serveAddr: loopback, proofLookupAddrs: [loopback, wildcard])
    }
    if hostPart == "localhost" {
        let loopback = "127.0.0.1:\(port)"
        return ServeTarget(controlAddr: loopback, serveAddr: loopback, proofLookupAddrs: [loopback])
    }
    if isStrictLoopbackIPv4(hostPart) {
        let addr = "\(hostPart):\(port)"
        return ServeTarget(controlAddr: addr, serveAddr: addr, proofLookupAddrs: [addr])
    }
    return fallback
}

// MARK: - Crypto & Local HMAC Instance Proof

func sha256Hex(_ input: String) -> String {
    let digest = SHA256.hash(data: Data(input.utf8))
    return digest.map { String(format: "%02x", $0) }.joined()
}

func randomHexBytes(_ count: Int) -> String {
    var bytes = [UInt8](repeating: 0, count: count)
    arc4random_buf(&bytes, count)
    return bytes.map { String(format: "%02x", $0) }.joined()
}

func hexDecode(_ hex: String) -> Data? {
    let trimmed = hex.trimmingCharacters(in: .whitespacesAndNewlines)
    guard !trimmed.isEmpty, trimmed.count % 2 == 0 else { return nil }
    var data = Data()
    data.reserveCapacity(trimmed.count / 2)
    var index = trimmed.startIndex
    while index < trimmed.endIndex {
        let next = trimmed.index(index, offsetBy: 2)
        guard let byte = UInt8(trimmed[index..<next], radix: 16) else {
            return nil
        }
        data.append(byte)
        index = next
    }
    return data
}

func computeInstanceHMAC(token: String, challenge: String) -> String {
    let key = SymmetricKey(data: Data(token.utf8))
    let mac = HMAC<SHA256>.authenticationCode(for: Data(challenge.utf8), using: key)
    return mac.map { String(format: "%02x", $0) }.joined()
}

func verifyInstanceHMAC(token: String, challenge: String, gotProof: String?) -> Bool {
    guard !token.isEmpty, !challenge.isEmpty, let rawProof = gotProof else {
        return false
    }
    guard let proofBytes = hexDecode(rawProof), proofBytes.count == 32 else {
        return false
    }
    let key = SymmetricKey(data: Data(token.utf8))
    return HMAC<SHA256>.isValidAuthenticationCode(
        proofBytes,
        authenticating: Data(challenge.utf8),
        using: key
    )
}

func currentUserHomeDirectory() -> String {
    if let envHome = ProcessInfo.processInfo.environment["HOME"]?.trimmingCharacters(in: .whitespacesAndNewlines),
       !envHome.isEmpty {
        return URL(fileURLWithPath: envHome).standardized.path
    }
    return FileManager.default.homeDirectoryForCurrentUser.standardized.path
}

func instanceProofFilename(for addr: String) -> String {
    let prefix = String(sha256Hex(addr).prefix(24))
    return "instance-\(prefix).json"
}

func instanceProofFilePath(for addr: String, homeDir: String = currentUserHomeDirectory()) -> String {
    let runtimeDir = (homeDir as NSString).appendingPathComponent(".babel_runtime")
    return (runtimeDir as NSString).appendingPathComponent(instanceProofFilename(for: addr))
}

private struct InstanceProofRecord: Decodable {
    let addr: String
    let pid: Int?
    let token: String
}

/// Reads and validates `~/.babel_runtime/instance-<sha256(addr)[:24]>.json`
/// with strict non-symlink, current-UID ownership, and 0700/0600 permission checks
/// mirroring `babel-go/cli_wrap.go:readInstanceProofToken`.
func readInstanceProofToken(for addr: String, homeDir: String = currentUserHomeDirectory()) -> String? {
    let proofPath = instanceProofFilePath(for: addr, homeDir: homeDir)
    let runtimeDir = (proofPath as NSString).deletingLastPathComponent
    let uid = getuid()

    var dirStat = stat()
    guard lstat(runtimeDir, &dirStat) == 0 else { return nil }
    guard (dirStat.st_mode & S_IFMT) == S_IFDIR else { return nil }
    guard dirStat.st_uid == uid else { return nil }
    guard (dirStat.st_mode & 0o077) == 0 else { return nil }

    var fileStat = stat()
    guard lstat(proofPath, &fileStat) == 0 else { return nil }
    guard (fileStat.st_mode & S_IFMT) == S_IFREG else { return nil }
    guard fileStat.st_uid == uid else { return nil }
    guard (fileStat.st_mode & 0o077) == 0 else { return nil }
    guard fileStat.st_size > 0 && fileStat.st_size <= 4096 else { return nil }

    guard let data = try? Data(contentsOf: URL(fileURLWithPath: proofPath)),
          data.count <= 4096,
          let record = try? JSONDecoder().decode(InstanceProofRecord.self, from: data),
          record.addr == addr,
          record.token.count >= 32 else {
        return nil
    }
    return record.token
}

func resolveInstanceProofToken(for target: ServeTarget, homeDir: String = currentUserHomeDirectory()) -> String? {
    for addr in target.proofLookupAddrs {
        if let token = readInstanceProofToken(for: addr, homeDir: homeDir) {
            return token
        }
    }
    return nil
}

func configFileExists(homeDir: String = currentUserHomeDirectory()) -> Bool {
    if let overridePath = ProcessInfo.processInfo.environment["BABEL_CONFIG"]?
        .trimmingCharacters(in: .whitespacesAndNewlines),
       !overridePath.isEmpty {
        return FileManager.default.fileExists(atPath: overridePath)
    }
    let homeConfig = (homeDir as NSString).appendingPathComponent(".babel_config.json")
    return FileManager.default.fileExists(atPath: homeConfig)
}

func currentAuthToken() -> String? {
    guard let raw = ProcessInfo.processInfo.environment["BABEL_AUTH_TOKEN"]?
        .trimmingCharacters(in: .whitespacesAndNewlines),
          !raw.isEmpty else {
        return nil
    }
    return raw
}

// MARK: - API Models

private func normalizedNonEmpty(_ raw: String?) -> String? {
    guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
        return nil
    }
    return trimmed
}

struct HealthzGuardrailAlert: Decodable, Equatable, Sendable {
    let id: String?
    let kind: String?
    let severity: String?
    let detail: String?
    let timestamp: String?
    let model: String?

    init(
        id: String? = nil,
        kind: String?,
        severity: String?,
        detail: String?,
        timestamp: String?,
        model: String?
    ) {
        self.id = id
        self.kind = kind
        self.severity = severity
        self.detail = detail
        self.timestamp = timestamp
        self.model = model
    }
}

struct HealthzResponse: Decodable, Sendable {
    let status: String
    let version: String?
    let instanceID: String?
    let proxyMode: String?
    let policyMode: String?
    let effectivePreset: String?
    let strategyPreset: String?
    let configuredPreset: String?
    let proxySpeed: ProxySpeedInfo?
    let metrics: HealthzMetrics?
    let roi: HealthzROI?
    let guardrailAlertsTotal: Int?
    let latestGuardrailAlert: HealthzGuardrailAlert?
    let hourlySpendUSD: Double?
    let dailySpendUSD: Double?

    enum CodingKeys: String, CodingKey {
        case status
        case version
        case instanceID = "instance_id"
        case proxyMode = "proxy_mode"
        case policyMode = "policy_mode"
        case effectivePreset = "effective_preset"
        case strategyPreset = "strategy_preset"
        case configuredPreset = "configured_preset"
        case proxySpeed = "proxy_speed"
        case metrics
        case roi
        case guardrailAlertsTotal = "guardrail_alerts_total"
        case latestGuardrailAlert = "latest_guardrail_alert"
        case hourlySpendUSD = "hourly_spend_usd"
        case dailySpendUSD = "daily_spend_usd"
    }

    var resolvedProxyMode: String {
        let raw = (proxyMode ?? policyMode ?? proxySpeed?.proxyMode ?? "active")
            .trimmingCharacters(in: .whitespacesAndNewlines)
            .lowercased()
        switch raw {
        case "active", "dry_run", "passthrough":
            return raw
        default:
            return proxySpeed?.dryRun == true ? "dry_run" : "active"
        }
    }

    var resolvedPreset: String {
        let raw = (effectivePreset ?? strategyPreset ?? configuredPreset ?? "balanced")
            .trimmingCharacters(in: .whitespacesAndNewlines)
            .lowercased()
        switch raw {
        case "balanced", "instant", "local_only", "custom":
            return raw
        default:
            return "balanced"
        }
    }
}

struct ProxySpeedInfo: Decodable, Sendable {
    let dryRun: Bool?
    let proxyMode: String?

    enum CodingKeys: String, CodingKey {
        case dryRun = "dry_run"
        case proxyMode = "proxy_mode"
    }
}

struct HealthzMetrics: Decodable, Sendable {
    let requestsTotal: Int64?
    let adoptedOrigTokensTotal: Int64?
    let adoptedSavedTokensTotal: Int64?

    enum CodingKeys: String, CodingKey {
        case requestsTotal = "requests_total"
        case adoptedOrigTokensTotal = "adopted_orig_tokens_total"
        case adoptedSavedTokensTotal = "adopted_saved_tokens_total"
    }
}

struct HealthzROI: Decodable, Sendable {
    let pricingConfigured: Bool?
    let netSavedUSD: Double?

    enum CodingKeys: String, CodingKey {
        case pricingConfigured = "pricing_configured"
        case netSavedUSD = "net_saved_usd"
    }
}

struct LedgerResponse: Decodable, Sendable {
    let range: String?
    let summary: LedgerNetSummary?
    let proxyActual: LedgerProxyActual?
    let dryRunPotential: LedgerDryRunPotential?

    enum CodingKeys: String, CodingKey {
        case range
        case summary
        case proxyActual = "proxy_actual"
        case dryRunPotential = "dry_run_potential"
    }
}

struct LedgerNetSummary: Decodable, Sendable {
    let netSavedUSD: Double?
    let pricingConfigured: Bool?

    enum CodingKeys: String, CodingKey {
        case netSavedUSD = "net_saved_usd"
        case pricingConfigured = "pricing_configured"
    }
}

struct LedgerProxyActual: Decodable, Sendable {
    let requests: Int64?
    let totalOrigTokens: Int64?
    let savedTokens: Int64?
    let fullTrafficSavingsRatePct: Double?

    enum CodingKeys: String, CodingKey {
        case requests
        case totalOrigTokens = "total_orig_tokens"
        case savedTokens = "saved_tokens"
        case fullTrafficSavingsRatePct = "full_traffic_savings_rate_pct"
    }
}

struct LedgerDryRunPotential: Decodable, Sendable {
    let requests: Int64?
    let origTokens: Int64?
    let potentialSavedTokens: Int64?
    let potentialSavingsRatePct: Double?

    enum CodingKeys: String, CodingKey {
        case requests
        case origTokens = "orig_tokens"
        case potentialSavedTokens = "potential_saved_tokens"
        case potentialSavingsRatePct = "potential_savings_rate_pct"
    }
}

struct UpdatePolicyRequest: Encodable, Sendable {
    let action: String
    let proxyMode: String?
    let strategyPreset: String?

    enum CodingKeys: String, CodingKey {
        case action
        case proxyMode = "proxy_mode"
        case strategyPreset = "strategy_preset"
    }

    init(proxyMode: String? = nil, strategyPreset: String? = nil) {
        self.action = "update_policy"
        self.proxyMode = proxyMode
        self.strategyPreset = strategyPreset
    }
}

struct UpdatePolicyResponse: Decodable, Sendable {
    let status: String?
    let proxyMode: String?
    let effectivePreset: String?
    let strategyPreset: String?

    enum CodingKeys: String, CodingKey {
        case status
        case proxyMode = "proxy_mode"
        case effectivePreset = "effective_preset"
        case strategyPreset = "strategy_preset"
    }
}

// MARK: - Telemetry Snapshot & Formatting

enum ConnectionState: Equatable, Sendable {
    case starting
    case onlineManaged
    case onlineExternal
    case unverifiedListener
    case offline
}

struct TraySnapshot: Equatable, Sendable {
    var connection: ConnectionState = .starting
    var proxyMode: String = "active"
    var strategyPreset: String = "balanced"
    var savedTokens24h: Int64 = 0
    var savingsRatePct24h: Double = 0
    var dryRunPotentialTokens24h: Int64 = 0
    var dryRunPotentialRatePct24h: Double = 0
    var netSavedUSD24h: Double = 0
    var ledgerAuthRequired: Bool = false
    var version: String = ""
    var guardrailAlertsTotal: Int = 0
    var latestGuardrailAlert: HealthzGuardrailAlert? = nil
    var acknowledgedGuardrailAlertsCount: Int = 0
    var acknowledgedAlertID: String? = nil
    var lastInstanceID: String? = nil

    var isOnline: Bool {
        connection == .onlineManaged || connection == .onlineExternal
    }

    var hasUnacknowledgedGuardrailAlert: Bool {
        guard isOnline && guardrailAlertsTotal > 0 else {
            return false
        }
        if guardrailAlertsTotal > acknowledgedGuardrailAlertsCount {
            return true
        }
        if let latestID = normalizedNonEmpty(latestGuardrailAlert?.id),
           latestID != acknowledgedAlertID {
            return true
        }
        return false
    }

    mutating func applyGuardrailSummary(
        alertsTotal: Int?,
        latestAlert: HealthzGuardrailAlert?,
        instanceID: String? = nil
    ) {
        let normalizedInstanceID = normalizedNonEmpty(instanceID)
        let instanceChanged = normalizedInstanceID != nil &&
            lastInstanceID != nil &&
            normalizedInstanceID != lastInstanceID
        if let normalizedInstanceID {
            lastInstanceID = normalizedInstanceID
        }

        let total = max(0, alertsTotal ?? 0)
        if instanceChanged || total < acknowledgedGuardrailAlertsCount {
            acknowledgedGuardrailAlertsCount = 0
            acknowledgedAlertID = nil
        }
        guardrailAlertsTotal = total
        latestGuardrailAlert = total > 0 ? latestAlert : nil
    }

    mutating func acknowledgeGuardrailAlerts() {
        acknowledgedGuardrailAlertsCount = max(acknowledgedGuardrailAlertsCount, guardrailAlertsTotal)
        acknowledgedAlertID = normalizedNonEmpty(latestGuardrailAlert?.id)
    }
}

func formatCompactTokens(_ tokens: Int64) -> String {
    let value = max(Int64(0), tokens)
    if value >= 1_000_000 {
        return String(format: "%.1fM", locale: Locale(identifier: "en_US_POSIX"), Double(value) / 1_000_000.0)
    }
    if value >= 1_000 {
        return String(format: "%.1fk", locale: Locale(identifier: "en_US_POSIX"), Double(value) / 1_000.0)
    }
    return "\(value)"
}

func formatCommaInteger(_ value: Int64) -> String {
    let formatter = NumberFormatter()
    formatter.locale = Locale(identifier: "en_US_POSIX")
    formatter.numberStyle = .decimal
    formatter.usesGroupingSeparator = true
    formatter.groupingSize = 3
    formatter.groupingSeparator = ","
    formatter.maximumFractionDigits = 0
    return formatter.string(from: NSNumber(value: max(Int64(0), value))) ?? "\(value)"
}

func formatUSD(_ amount: Double) -> String {
    let safe = amount.isFinite ? amount : 0.0
    if safe < 0 {
        return String(format: "-$%.4f", locale: Locale(identifier: "en_US_POSIX"), abs(safe))
    }
    return String(format: "$%.4f", locale: Locale(identifier: "en_US_POSIX"), safe)
}

func displayProxyModeLabel(_ mode: String) -> String {
    switch mode {
    case "active":
        return "实时压缩"
    case "dry_run":
        return "Dry-Run 测算"
    case "passthrough":
        return "完全透传"
    default:
        return "实时压缩"
    }
}

func displayPresetLabel(_ preset: String) -> String {
    switch preset {
    case "balanced":
        return "Balanced"
    case "instant":
        return "Instant"
    case "local_only":
        return "Local Only"
    case "custom":
        return "Custom"
    default:
        return "Balanced"
    }
}

func formatStatusBarTitle(snapshot: TraySnapshot) -> String {
    let baseTitle: String
    switch snapshot.connection {
    case .starting:
        baseTitle = "Babel"
    case .offline, .unverifiedListener:
        baseTitle = "离线"
    case .onlineManaged, .onlineExternal:
        switch snapshot.proxyMode {
        case "passthrough":
            baseTitle = "暂停"
        case "dry_run":
            if snapshot.dryRunPotentialTokens24h > 0 {
                let pct = max(0, min(99, Int(snapshot.dryRunPotentialRatePct24h.rounded())))
                if pct > 0 {
                    baseTitle = "Dry -\(pct)% · \(formatCompactTokens(snapshot.dryRunPotentialTokens24h))"
                } else {
                    baseTitle = "Dry -\(formatCompactTokens(snapshot.dryRunPotentialTokens24h))"
                }
            } else {
                baseTitle = "Dry-Run"
            }
        default:
            if snapshot.savedTokens24h > 0 {
                let pct = max(0, min(99, Int(snapshot.savingsRatePct24h.rounded())))
                if pct > 0 {
                    baseTitle = "-\(pct)% · \(formatCompactTokens(snapshot.savedTokens24h))"
                } else {
                    baseTitle = "-\(formatCompactTokens(snapshot.savedTokens24h))"
                }
            } else {
                baseTitle = "Babel"
            }
        }
    }

    if snapshot.hasUnacknowledgedGuardrailAlert {
        if baseTitle == "Babel" {
            return "⚠ 护栏"
        }
        return "⚠ 护栏 · \(baseTitle)"
    }
    return baseTitle
}

func displayGuardrailKindLabel(_ kind: String?) -> String {
    let trimmed = (kind ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
    switch trimmed.lowercased() {
    case "loop_detected":
        return "死循环检测"
    case "hourly_budget":
        return "小时预算超限"
    case "daily_budget":
        return "每日预算超限"
    case "":
        return "安全护栏"
    default:
        return trimmed
    }
}

func sanitizeMenuInlineText(_ raw: String, maxLength: Int) -> String {
    let cleaned = raw
        .components(separatedBy: .controlCharacters)
        .joined(separator: " ")
        .split(whereSeparator: { $0.isWhitespace })
        .joined(separator: " ")
    if cleaned.count <= maxLength {
        return cleaned
    }
    if maxLength <= 1 {
        return String(cleaned.prefix(max(0, maxLength)))
    }
    return String(cleaned.prefix(maxLength - 1)) + "…"
}

func formatGuardrailAlertLine(snapshot: TraySnapshot) -> String? {
    guard snapshot.hasUnacknowledgedGuardrailAlert else {
        return nil
    }
    let count = snapshot.guardrailAlertsTotal
    guard let alert = snapshot.latestGuardrailAlert else {
        return "⚠ 护栏告警 (\(count))"
    }
    let kindLabel = displayGuardrailKindLabel(alert.kind)
    let sevRaw = (alert.severity ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
    let sevTag = (sevRaw == "blocked" || sevRaw == "block") ? "[已拦截] " : ""
    let detail = sanitizeMenuInlineText(alert.detail ?? "", maxLength: 44)
    if detail.isEmpty {
        return "⚠ 护栏告警 (\(count))：\(sevTag)\(kindLabel)"
    }
    return "⚠ 护栏告警 (\(count))：\(sevTag)\(kindLabel) · \(detail)"
}

func formatStatusLine(snapshot: TraySnapshot, target: ServeTarget) -> String {
    switch snapshot.connection {
    case .starting:
        return "状态：启动中 (\(target.controlAddr))"
    case .onlineManaged:
        return "状态：运行中 (\(target.controlAddr))"
    case .onlineExternal:
        return "状态：运行中 · 外部实例 (\(target.controlAddr))"
    case .unverifiedListener:
        return "状态：端口未通过校验 (\(target.controlAddr))"
    case .offline:
        return "状态：离线 (\(target.controlAddr))"
    }
}

func formatSavingsLine(snapshot: TraySnapshot) -> String {
    if !snapshot.isOnline {
        return "今日已省：--"
    }
    if snapshot.ledgerAuthRequired {
        return "今日已省：需配置 BABEL_AUTH_TOKEN"
    }
    return "今日已省：\(formatCommaInteger(snapshot.savedTokens24h)) tok · \(formatUSD(snapshot.netSavedUSD24h))"
}

func formatPolicyLine(snapshot: TraySnapshot) -> String {
    if !snapshot.isOnline {
        return "模式：-- · 预设：--"
    }
    return "模式：\(displayProxyModeLabel(snapshot.proxyMode)) · 预设：\(displayPresetLabel(snapshot.strategyPreset))"
}

enum ClientEnvSnippet: CaseIterable {
    case claudeCode
    case openaiCodex
    case geminiCLI

    func exportLine(for target: ServeTarget) -> String {
        switch self {
        case .claudeCode:
            return "export ANTHROPIC_BASE_URL=\"\(target.baseURLString)\""
        case .openaiCodex:
            return "export OPENAI_BASE_URL=\"\(target.baseURLString)/v1\""
        case .geminiCLI:
            return "export GOOGLE_GEMINI_BASE_URL=\"\(target.baseURLString)\""
        }
    }
}

// MARK: - Monochrome Geometric Babel Status Bar Icon (18x18 pt, Template)

func makeBabelTemplateIcon() -> NSImage {
    let size = NSSize(width: 18, height: 18)
    let image = NSImage(size: size, flipped: false) { _ in
        NSColor.black.setFill()
        // Five stepped architectural tiers inspired by the Babel tower mark,
        // pixel-aligned on an 18x18 pt canvas for crisp Retina & 1x rendering.
        let bricks: [NSRect] = [
            // Tier 1 (base)
            NSRect(x: 1.5, y: 2.0, width: 15.0, height: 2.0),
            // Tier 2 (split brick)
            NSRect(x: 2.5, y: 5.0, width: 2.0, height: 2.0),
            NSRect(x: 5.5, y: 5.0, width: 10.0, height: 2.0),
            // Tier 3 (split brick)
            NSRect(x: 3.5, y: 8.0, width: 2.5, height: 2.0),
            NSRect(x: 7.0, y: 8.0, width: 7.5, height: 2.0),
            // Tier 4 (split brick)
            NSRect(x: 4.5, y: 11.0, width: 2.5, height: 2.0),
            NSRect(x: 8.0, y: 11.0, width: 5.5, height: 2.0),
            // Tier 5 (capstone)
            NSRect(x: 6.0, y: 14.0, width: 6.0, height: 2.0),
        ]
        for rect in bricks {
            let path = NSBezierPath(roundedRect: rect, xRadius: 0.45, yRadius: 0.45)
            path.fill()
        }
        return true
    }
    image.isTemplate = true
    return image
}

// MARK: - Loopback HTTP Client (Zero-Redirect, Bypass System Proxy)

private final class NoRedirectSessionDelegate: NSObject, URLSessionTaskDelegate, @unchecked Sendable {
    func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest,
        completionHandler: @escaping (URLRequest?) -> Void
    ) {
        completionHandler(nil)
    }
}

enum ProbeResult: Sendable {
    case verified(HealthzResponse)
    case unverifiedListener
    case unreachable
}

final class LoopbackBabelClient: @unchecked Sendable {
    let target: ServeTarget
    private let delegate = NoRedirectSessionDelegate()
    private let session: URLSession

    init(target: ServeTarget) {
        self.target = target
        let config = URLSessionConfiguration.ephemeral
        config.requestCachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        config.urlCache = nil
        config.httpCookieStorage = nil
        config.httpShouldSetCookies = false
        config.timeoutIntervalForRequest = 2.0
        config.timeoutIntervalForResource = 3.0
        // Bypass HTTP_PROXY / HTTPS_PROXY so loopback probes stay strictly local.
        config.connectionProxyDictionary = [:]
        self.session = URLSession(configuration: config, delegate: delegate, delegateQueue: nil)
    }

    func probeVerifiedHealthz(completion: @escaping @Sendable (ProbeResult) -> Void) {
        let token = resolveInstanceProofToken(for: target)
        let challenge = randomHexBytes(16)
        var request = URLRequest(url: target.endpointURL("/healthz"))
        request.httpMethod = "GET"
        request.timeoutInterval = 1.8
        request.setValue(challenge, forHTTPHeaderField: "X-Babel-Instance-Challenge")

        session.dataTask(with: request) { data, response, error in
            guard error == nil, let http = response as? HTTPURLResponse else {
                completion(.unreachable)
                return
            }
            let serviceHeader = http.value(forHTTPHeaderField: "X-Babel-Service")
            guard http.statusCode == 200, serviceHeader == "babel-compiler" else {
                completion(.unverifiedListener)
                return
            }
            guard let expectedToken = token,
                  verifyInstanceHMAC(
                      token: expectedToken,
                      challenge: challenge,
                      gotProof: http.value(forHTTPHeaderField: "X-Babel-Instance-Proof")
                  ) else {
                completion(.unverifiedListener)
                return
            }
            guard let body = data,
                  let decoded = try? JSONDecoder().decode(HealthzResponse.self, from: body),
                  decoded.status == "ok" else {
                completion(.unverifiedListener)
                return
            }
            completion(.verified(decoded))
        }.resume()
    }

    enum LedgerFetchResult: Sendable {
        case ok(LedgerResponse)
        case unauthorized
        case failed
    }

    /// Must ONLY be called after `probeVerifiedHealthz` verified the local HMAC instance proof.
    func fetchLedger24h(completion: @escaping @Sendable (LedgerFetchResult) -> Void) {
        var request = URLRequest(url: target.endpointURL("/api/ledger?range=24h"))
        request.httpMethod = "GET"
        request.timeoutInterval = 2.5
        if let authToken = currentAuthToken() {
            request.setValue(authToken, forHTTPHeaderField: "X-Babel-Auth-Token")
        }
        session.dataTask(with: request) { data, response, error in
            guard error == nil, let http = response as? HTTPURLResponse else {
                completion(.failed)
                return
            }
            if http.statusCode == 401 {
                completion(.unauthorized)
                return
            }
            guard http.statusCode == 200,
                  let body = data,
                  let decoded = try? JSONDecoder().decode(LedgerResponse.self, from: body) else {
                completion(.failed)
                return
            }
            completion(.ok(decoded))
        }.resume()
    }

    enum UpdatePolicyResult: Sendable {
        case ok(UpdatePolicyResponse)
        case unauthorized
        case failed
    }

    /// Re-verifies HMAC instance proof right before sending any management mutation
    /// (ensuring `BABEL_AUTH_TOKEN` is never transmitted to an unverified listener).
    func updatePolicy(
        proxyMode: String? = nil,
        strategyPreset: String? = nil,
        completion: @escaping @Sendable (UpdatePolicyResult) -> Void
    ) {
        probeVerifiedHealthz { [weak self] probe in
            guard let self else {
                completion(.failed)
                return
            }
            guard case .verified = probe else {
                completion(.failed)
                return
            }
            let payload = UpdatePolicyRequest(proxyMode: proxyMode, strategyPreset: strategyPreset)
            guard let body = try? JSONEncoder().encode(payload) else {
                completion(.failed)
                return
            }
            var request = URLRequest(url: self.target.endpointURL("/api/logs"))
            request.httpMethod = "POST"
            request.timeoutInterval = 2.5
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            if let authToken = currentAuthToken() {
                request.setValue(authToken, forHTTPHeaderField: "X-Babel-Auth-Token")
            }
            request.httpBody = body

            self.session.dataTask(with: request) { data, response, error in
                guard error == nil, let http = response as? HTTPURLResponse else {
                    completion(.failed)
                    return
                }
                if http.statusCode == 401 {
                    completion(.unauthorized)
                    return
                }
                guard http.statusCode == 200,
                      let data,
                      let decoded = try? JSONDecoder().decode(UpdatePolicyResponse.self, from: data) else {
                    completion(.failed)
                    return
                }
                completion(.ok(decoded))
            }.resume()
        }
    }
}

// MARK: - AppKit Menu Bar Application Delegate

@MainActor
final class BabelTrayAppDelegate: NSObject, NSApplicationDelegate {
    private let target: ServeTarget
    private let client: LoopbackBabelClient
    private let homeDir: String

    private var statusItem: NSStatusItem?
    private var pollTimer: Timer?
    private var startupProbeTimer: Timer?
    private var startupProbeAttempts = 0

    private var managedProcess: Process?
    private var isPolling = false
    private var isRestarting = false
    private var shouldOpenFirstRunBrowser = false
    private var didOpenFirstRunBrowser = false
    private var snapshot = TraySnapshot()

    // Signal sources so SIGINT / SIGTERM cleanly reap our managed child process.
    private var sigtermSource: DispatchSourceSignal?
    private var sigintSource: DispatchSourceSignal?

    // Menu references for live updates without rebuilding the menu while open.
    private let statusMenuItem = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private let savingsMenuItem = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private let policyMenuItem = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private let guardrailAlertMenuItem = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private let acknowledgeGuardrailMenuItem = NSMenuItem(title: "确认忽略护栏告警", action: #selector(acknowledgeGuardrailAlert), keyEquivalent: "")
    private let openConsoleMenuItem = NSMenuItem(title: "打开 Web 控制台", action: #selector(openWebConsole), keyEquivalent: "")
    private let restartMenuItem = NSMenuItem(title: "重启托管代理", action: #selector(restartManagedProxy), keyEquivalent: "")

    private var modeItems: [String: NSMenuItem] = [:]
    private var presetItems: [String: NSMenuItem] = [:]

    override init() {
        self.homeDir = currentUserHomeDirectory()
        self.target = normalizeServeTarget(ProcessInfo.processInfo.environment["BABEL_SERVE_ADDR"])
        self.client = LoopbackBabelClient(target: target)
        super.init()
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        NSApp.setActivationPolicy(.accessory)
        installSignalHandlers()
        setupStatusItemAndMenu()
        refreshUI()
        bootstrapDaemonLifecycle()
        startPeriodicPolling()
    }

    func applicationWillTerminate(_ notification: Notification) {
        pollTimer?.invalidate()
        pollTimer = nil
        startupProbeTimer?.invalidate()
        startupProbeTimer = nil
        terminateManagedProcessSynchronously()
    }

    // MARK: - Signal Handling

    private func installSignalHandlers() {
        signal(SIGTERM, SIG_IGN)
        let term = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .main)
        term.setEventHandler {
            NSApp.terminate(nil)
        }
        term.resume()
        sigtermSource = term

        signal(SIGINT, SIG_IGN)
        let intr = DispatchSource.makeSignalSource(signal: SIGINT, queue: .main)
        intr.setEventHandler {
            NSApp.terminate(nil)
        }
        intr.resume()
        sigintSource = intr
    }

    // MARK: - Menu Construction

    private func setupStatusItemAndMenu() {
        let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        if let button = item.button {
            button.image = makeBabelTemplateIcon()
            button.imagePosition = .imageLeading
            button.font = NSFont.monospacedDigitSystemFont(ofSize: NSFont.systemFontSize, weight: .regular)
            button.toolTip = "Babel Compiler 透明代理 (\(target.controlAddr))"
        }

        let menu = NSMenu()
        menu.autoenablesItems = false

        statusMenuItem.isEnabled = false
        savingsMenuItem.isEnabled = false
        policyMenuItem.isEnabled = false
        guardrailAlertMenuItem.isEnabled = false
        guardrailAlertMenuItem.isHidden = true
        acknowledgeGuardrailMenuItem.target = self
        acknowledgeGuardrailMenuItem.isEnabled = false
        acknowledgeGuardrailMenuItem.isHidden = true
        menu.addItem(statusMenuItem)
        menu.addItem(savingsMenuItem)
        menu.addItem(policyMenuItem)
        menu.addItem(guardrailAlertMenuItem)
        menu.addItem(acknowledgeGuardrailMenuItem)
        menu.addItem(.separator())

        openConsoleMenuItem.target = self
        menu.addItem(openConsoleMenuItem)
        menu.addItem(.separator())

        // Proxy mode submenu
        let modeParent = NSMenuItem(title: "代理模式", action: nil, keyEquivalent: "")
        let modeSubmenu = NSMenu()
        modeSubmenu.autoenablesItems = false
        let modeSpecs: [(key: String, title: String)] = [
            ("active", "实时压缩 (active)"),
            ("dry_run", "Dry-Run 测算 (dry_run)"),
            ("passthrough", "完全透传 (passthrough)"),
        ]
        for spec in modeSpecs {
            let mi = NSMenuItem(title: spec.title, action: #selector(selectProxyMode(_:)), keyEquivalent: "")
            mi.target = self
            mi.representedObject = spec.key
            modeSubmenu.addItem(mi)
            modeItems[spec.key] = mi
        }
        modeParent.submenu = modeSubmenu
        menu.addItem(modeParent)

        // Strategy preset submenu
        let presetParent = NSMenuItem(title: "压缩策略", action: nil, keyEquivalent: "")
        let presetSubmenu = NSMenu()
        presetSubmenu.autoenablesItems = false
        let presetSpecs: [(key: String, title: String)] = [
            ("balanced", "Balanced（推荐）"),
            ("instant", "Instant（极速）"),
            ("local_only", "Local Only（严格无损）"),
        ]
        for spec in presetSpecs {
            let pi = NSMenuItem(title: spec.title, action: #selector(selectStrategyPreset(_:)), keyEquivalent: "")
            pi.target = self
            pi.representedObject = spec.key
            presetSubmenu.addItem(pi)
            presetItems[spec.key] = pi
        }
        presetParent.submenu = presetSubmenu
        menu.addItem(presetParent)

        // Client env copy submenu
        let copyParent = NSMenuItem(title: "复制客户端接入变量", action: nil, keyEquivalent: "")
        let copySubmenu = NSMenu()
        copySubmenu.autoenablesItems = false
        let copySpecs: [(snippet: ClientEnvSnippet, title: String)] = [
            (.claudeCode, "Claude Code (ANTHROPIC_BASE_URL)"),
            (.openaiCodex, "Codex / OpenAI SDK (OPENAI_BASE_URL)"),
            (.geminiCLI, "Gemini CLI (GOOGLE_GEMINI_BASE_URL)"),
        ]
        for spec in copySpecs {
            let ci = NSMenuItem(title: spec.title, action: #selector(copyClientEnv(_:)), keyEquivalent: "")
            ci.target = self
            ci.representedObject = spec.snippet.exportLine(for: target)
            copySubmenu.addItem(ci)
        }
        copyParent.submenu = copySubmenu
        menu.addItem(copyParent)

        menu.addItem(.separator())

        restartMenuItem.target = self
        menu.addItem(restartMenuItem)

        let quitItem = NSMenuItem(title: "退出 Babel", action: #selector(quitApplication), keyEquivalent: "q")
        quitItem.target = self
        menu.addItem(quitItem)

        item.menu = menu
        statusItem = item
    }

    // MARK: - Daemon Lifecycle

    private func resolveBundledBabelURL() -> URL? {
        let fm = FileManager.default
        if let sibling = Bundle.main.executableURL?
            .deletingLastPathComponent()
            .appendingPathComponent("babel"),
           fm.isExecutableFile(atPath: sibling.path) {
            return sibling
        }
        let bundleCandidate = Bundle.main.bundleURL
            .appendingPathComponent("Contents/MacOS/babel")
        if fm.isExecutableFile(atPath: bundleCandidate.path) {
            return bundleCandidate
        }
        return nil
    }

    private func bootstrapDaemonLifecycle() {
        let hadConfigBeforeLaunch = configFileExists(homeDir: homeDir)
        isPolling = true

        client.probeVerifiedHealthz { [weak self] probe in
            DispatchQueue.main.async {
                guard let self else { return }
                switch probe {
                case .verified(let health):
                    // Existing healthy & HMAC-verified Babel instance: attach gracefully without opening browser or spawning duplicate.
                    self.applyVerifiedHealthz(health, isManaged: false)
                    self.fetchLedgerAfterVerifiedHealthz()
                case .unverifiedListener:
                    self.snapshot.connection = .unverifiedListener
                    self.isPolling = false
                    self.refreshUI()
                case .unreachable:
                    self.isPolling = false
                    self.shouldOpenFirstRunBrowser = !hadConfigBeforeLaunch
                    self.spawnManagedBabel()
                }
            }
        }
    }

    private func spawnManagedBabel() {
        if let existing = managedProcess, existing.isRunning {
            return
        }
        guard let babelURL = resolveBundledBabelURL() else {
            snapshot.connection = .offline
            refreshUI()
            return
        }

        let proc = Process()
        proc.executableURL = babelURL
        proc.arguments = ["serve", target.serveAddr]
        proc.currentDirectoryURL = URL(fileURLWithPath: homeDir)
        proc.standardInput = FileHandle.nullDevice
        proc.standardOutput = FileHandle.nullDevice
        proc.standardError = FileHandle.nullDevice
        proc.terminationHandler = { [weak self] exited in
            DispatchQueue.main.async {
                guard let self else { return }
                if self.managedProcess === exited {
                    self.managedProcess = nil
                    if !self.isRestarting {
                        self.pollOnce()
                    }
                }
            }
        }

        do {
            try proc.run()
            managedProcess = proc
            snapshot.connection = .starting
            refreshUI()
            scheduleStartupReadinessProbes()
        } catch {
            managedProcess = nil
            snapshot.connection = .offline
            refreshUI()
        }
    }

    private func scheduleStartupReadinessProbes() {
        startupProbeTimer?.invalidate()
        startupProbeAttempts = 0
        let timer = Timer(timeInterval: 0.25, repeats: true) { [weak self] t in
            DispatchQueue.main.async {
                guard let self else {
                    t.invalidate()
                    return
                }
                self.startupProbeAttempts += 1
                if self.snapshot.isOnline || self.startupProbeAttempts > 24 {
                    t.invalidate()
                    self.startupProbeTimer = nil
                    return
                }
                self.pollOnce()
            }
        }
        RunLoop.main.add(timer, forMode: .common)
        startupProbeTimer = timer
    }

    /// Terminates ONLY the child `babel` process spawned by this tray app.
    /// Never signals any independently-started external `babel` daemon.
    private func terminateManagedProcessSynchronously() {
        guard let proc = managedProcess else { return }
        managedProcess = nil
        guard proc.isRunning else { return }
        terminateProcessGracefully(proc)
    }

    private nonisolated func terminateProcessGracefully(_ proc: Process) {
        let pid = proc.processIdentifier
        guard pid > 0, proc.isRunning else { return }
        _ = kill(pid, SIGTERM)
        let deadline = Date().addingTimeInterval(2.0)
        while proc.isRunning && Date() < deadline {
            usleep(50_000)
        }
        if proc.isRunning {
            _ = kill(pid, SIGKILL)
            let killDeadline = Date().addingTimeInterval(0.5)
            while proc.isRunning && Date() < killDeadline {
                usleep(25_000)
            }
        }
    }

    // MARK: - Periodic Polling (5s)

    private func startPeriodicPolling() {
        pollTimer?.invalidate()
        let timer = Timer(timeInterval: 5.0, repeats: true) { [weak self] _ in
            DispatchQueue.main.async {
                self?.pollOnce()
            }
        }
        RunLoop.main.add(timer, forMode: .common)
        pollTimer = timer
    }

    private func pollOnce() {
        if isPolling || isRestarting { return }
        isPolling = true
        let hasManagedChild = (managedProcess?.isRunning == true)

        client.probeVerifiedHealthz { [weak self] probe in
            DispatchQueue.main.async {
                guard let self else { return }
                switch probe {
                case .verified(let health):
                    self.applyVerifiedHealthz(health, isManaged: hasManagedChild)
                    self.fetchLedgerAfterVerifiedHealthz()
                case .unverifiedListener:
                    self.snapshot.connection = .unverifiedListener
                    self.isPolling = false
                    self.refreshUI()
                case .unreachable:
                    self.snapshot.connection = hasManagedChild ? .starting : .offline
                    self.isPolling = false
                    self.refreshUI()
                }
            }
        }
    }

    private func applyVerifiedHealthz(_ health: HealthzResponse, isManaged: Bool) {
        snapshot.connection = isManaged ? .onlineManaged : .onlineExternal
        snapshot.proxyMode = health.resolvedProxyMode
        snapshot.strategyPreset = health.resolvedPreset
        snapshot.version = health.version ?? ""
        snapshot.applyGuardrailSummary(
            alertsTotal: health.guardrailAlertsTotal,
            latestAlert: health.latestGuardrailAlert,
            instanceID: health.instanceID
        )

        // Keep fallback counters from /healthz if ledger hasn't responded yet.
        if let m = health.metrics,
           let saved = m.adoptedSavedTokensTotal,
           let orig = m.adoptedOrigTokensTotal,
           snapshot.savedTokens24h == 0 && saved > 0 {
            snapshot.savedTokens24h = saved
            snapshot.savingsRatePct24h = orig > 0 ? (Double(saved) / Double(orig) * 100.0) : 0
        }
        if let roi = health.roi, roi.pricingConfigured == true, let usd = roi.netSavedUSD, snapshot.netSavedUSD24h == 0 {
            snapshot.netSavedUSD24h = usd
        }

        if shouldOpenFirstRunBrowser && !didOpenFirstRunBrowser {
            didOpenFirstRunBrowser = true
            shouldOpenFirstRunBrowser = false
            NSWorkspace.shared.open(target.consoleURL)
        }
        refreshUI()
    }

    private func fetchLedgerAfterVerifiedHealthz() {
        client.fetchLedger24h { [weak self] result in
            DispatchQueue.main.async {
                guard let self else { return }
                switch result {
                case .ok(let ledger):
                    self.snapshot.ledgerAuthRequired = false
                    if let actual = ledger.proxyActual {
                        let saved = actual.savedTokens ?? 0
                        self.snapshot.savedTokens24h = saved
                        if let rate = actual.fullTrafficSavingsRatePct, rate.isFinite {
                            self.snapshot.savingsRatePct24h = rate
                        } else if let orig = actual.totalOrigTokens, orig > 0 {
                            self.snapshot.savingsRatePct24h = Double(saved) / Double(orig) * 100.0
                        } else {
                            self.snapshot.savingsRatePct24h = 0
                        }
                    }
                    if let dry = ledger.dryRunPotential {
                        let potential = dry.potentialSavedTokens ?? 0
                        self.snapshot.dryRunPotentialTokens24h = potential
                        if let rate = dry.potentialSavingsRatePct, rate.isFinite {
                            self.snapshot.dryRunPotentialRatePct24h = rate
                        } else if let orig = dry.origTokens, orig > 0 {
                            self.snapshot.dryRunPotentialRatePct24h = Double(potential) / Double(orig) * 100.0
                        } else {
                            self.snapshot.dryRunPotentialRatePct24h = 0
                        }
                    }
                    if let summary = ledger.summary {
                        self.snapshot.netSavedUSD24h = summary.netSavedUSD ?? 0
                    }
                case .unauthorized:
                    self.snapshot.ledgerAuthRequired = true
                case .failed:
                    break
                }
                self.isPolling = false
                self.refreshUI()
            }
        }
    }

    // MARK: - UI Sync

    private func refreshUI() {
        let alertLine = formatGuardrailAlertLine(snapshot: snapshot)

        if let button = statusItem?.button {
            let label = formatStatusBarTitle(snapshot: snapshot)
            button.title = " " + label
            if let alertLine {
                button.toolTip = "\(alertLine) | \(formatStatusLine(snapshot: snapshot, target: target))"
            } else {
                button.toolTip = "\(formatStatusLine(snapshot: snapshot, target: target)) | \(formatPolicyLine(snapshot: snapshot))"
            }
        }

        statusMenuItem.title = formatStatusLine(snapshot: snapshot, target: target)
        savingsMenuItem.title = formatSavingsLine(snapshot: snapshot)
        policyMenuItem.title = formatPolicyLine(snapshot: snapshot)

        if let alertLine {
            guardrailAlertMenuItem.title = alertLine
            guardrailAlertMenuItem.isHidden = false
            acknowledgeGuardrailMenuItem.isHidden = false
            acknowledgeGuardrailMenuItem.isEnabled = true
        } else {
            guardrailAlertMenuItem.title = ""
            guardrailAlertMenuItem.isHidden = true
            acknowledgeGuardrailMenuItem.isHidden = true
            acknowledgeGuardrailMenuItem.isEnabled = false
        }

        let canMutate = snapshot.isOnline && !snapshot.ledgerAuthRequired
        for (key, item) in modeItems {
            item.isEnabled = canMutate
            item.state = (snapshot.isOnline && snapshot.proxyMode == key) ? .on : .off
        }
        for (key, item) in presetItems {
            item.isEnabled = canMutate
            item.state = (snapshot.isOnline && snapshot.strategyPreset == key) ? .on : .off
        }

        openConsoleMenuItem.isEnabled = true
        // Never allow restarting an external independently-started daemon.
        restartMenuItem.isEnabled = !isRestarting && snapshot.connection != .onlineExternal && snapshot.connection != .unverifiedListener
    }

    // MARK: - Menu Actions

    @objc private func acknowledgeGuardrailAlert() {
        snapshot.acknowledgeGuardrailAlerts()
        refreshUI()
    }

    @objc private func openWebConsole() {
        NSWorkspace.shared.open(target.consoleURL)
    }

    @objc private func selectProxyMode(_ sender: NSMenuItem) {
        guard let mode = sender.representedObject as? String else { return }
        client.updatePolicy(proxyMode: mode) { [weak self] result in
            DispatchQueue.main.async {
                guard let self else { return }
                switch result {
                case .ok(let resp):
                    self.snapshot.ledgerAuthRequired = false
                    if let updatedMode = resp.proxyMode, !updatedMode.isEmpty {
                        self.snapshot.proxyMode = updatedMode
                    }
                    if let updatedPreset = resp.effectivePreset ?? resp.strategyPreset, !updatedPreset.isEmpty {
                        self.snapshot.strategyPreset = updatedPreset
                    }
                    self.refreshUI()
                case .unauthorized:
                    self.snapshot.ledgerAuthRequired = true
                    self.refreshUI()
                case .failed:
                    break
                }
                self.pollOnce()
            }
        }
    }

    @objc private func selectStrategyPreset(_ sender: NSMenuItem) {
        guard let preset = sender.representedObject as? String else { return }
        client.updatePolicy(strategyPreset: preset) { [weak self] result in
            DispatchQueue.main.async {
                guard let self else { return }
                switch result {
                case .ok(let resp):
                    self.snapshot.ledgerAuthRequired = false
                    if let updatedMode = resp.proxyMode, !updatedMode.isEmpty {
                        self.snapshot.proxyMode = updatedMode
                    }
                    if let updatedPreset = resp.effectivePreset ?? resp.strategyPreset, !updatedPreset.isEmpty {
                        self.snapshot.strategyPreset = updatedPreset
                    }
                    self.refreshUI()
                case .unauthorized:
                    self.snapshot.ledgerAuthRequired = true
                    self.refreshUI()
                case .failed:
                    break
                }
                self.pollOnce()
            }
        }
    }

    @objc private func copyClientEnv(_ sender: NSMenuItem) {
        guard let snippet = sender.representedObject as? String else { return }
        let pasteboard = NSPasteboard.general
        pasteboard.clearContents()
        pasteboard.setString(snippet, forType: .string)
    }

    @objc private func restartManagedProxy() {
        guard !isRestarting else { return }
        // Guard against ever restarting an external independently-started daemon.
        if snapshot.connection == .onlineExternal || snapshot.connection == .unverifiedListener {
            return
        }
        isRestarting = true
        let procToStop = managedProcess
        managedProcess = nil
        snapshot.connection = .starting
        refreshUI()

        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            guard let self else { return }
            if let procToStop, procToStop.isRunning {
                self.terminateProcessGracefully(procToStop)
            }
            DispatchQueue.main.async { [weak self] in
                guard let self else { return }
                self.isRestarting = false
                self.isPolling = true
                self.client.probeVerifiedHealthz { [weak self] probe in
                    DispatchQueue.main.async { [weak self] in
                        guard let self else { return }
                        switch probe {
                        case .verified(let health):
                            self.applyVerifiedHealthz(health, isManaged: false)
                            self.fetchLedgerAfterVerifiedHealthz()
                        case .unverifiedListener:
                            self.snapshot.connection = .unverifiedListener
                            self.isPolling = false
                            self.refreshUI()
                        case .unreachable:
                            self.isPolling = false
                            self.spawnManagedBabel()
                        }
                    }
                }
            }
        }
    }

    @objc private func quitApplication() {
        NSApp.terminate(nil)
    }
}

// MARK: - Headless Smoke Check (--smoke-check)

func runSmokeCheck() -> Int32 {
    func fail(_ message: String) -> Int32 {
        fputs("BabelTray smoke-check FAILED: \(message)\n", stderr)
        return 1
    }

    // 1. Loopback address normalization & SSRF rejection
    let addrCases: [(String?, String, [String])] = [
        (nil, "127.0.0.1:8080", ["127.0.0.1:8080"]),
        ("", "127.0.0.1:8080", ["127.0.0.1:8080"]),
        ("127.0.0.1:8081", "127.0.0.1:8081", ["127.0.0.1:8081"]),
        ("localhost:8082", "127.0.0.1:8082", ["127.0.0.1:8082"]),
        ("0.0.0.0:18080", "127.0.0.1:18080", ["127.0.0.1:18080", "0.0.0.0:18080"]),
        (":9090", "127.0.0.1:9090", ["127.0.0.1:9090", "0.0.0.0:9090"]),
        ("[::1]:8083", "[::1]:8083", ["[::1]:8083"]),
        ("[::]:8084", "[::1]:8084", ["[::1]:8084", "[::]:8084"]),
        ("192.168.1.50:8080", "127.0.0.1:8080", ["127.0.0.1:8080"]),
        ("http://user:pass@evil.example:8080", "127.0.0.1:8080", ["127.0.0.1:8080"]),
        ("127.0.0.1:0", "127.0.0.1:8080", ["127.0.0.1:8080"]),
    ]
    for (input, wantAddr, wantLookups) in addrCases {
        let got = normalizeServeTarget(input)
        if got.controlAddr != wantAddr || got.proofLookupAddrs != wantLookups {
            return fail("normalizeServeTarget(\(String(describing: input))) = \(got), want \(wantAddr) / \(wantLookups)")
        }
    }

    // 2. HMAC-SHA256 & instance proof filename (verified against Go's hmac/sha256 vectors)
    let knownMAC = computeInstanceHMAC(token: "key", challenge: "The quick brown fox jumps over the lazy dog")
    let expectedMAC = "f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8"
    guard knownMAC == expectedMAC else {
        return fail("HMAC-SHA256 vector mismatch: got \(knownMAC), want \(expectedMAC)")
    }
    guard verifyInstanceHMAC(token: "key", challenge: "The quick brown fox jumps over the lazy dog", gotProof: expectedMAC),
          verifyInstanceHMAC(token: "key", challenge: "The quick brown fox jumps over the lazy dog", gotProof: expectedMAC.uppercased()),
          !verifyInstanceHMAC(token: "key", challenge: "tampered", gotProof: expectedMAC),
          !verifyInstanceHMAC(token: "key", challenge: "The quick brown fox jumps over the lazy dog", gotProof: "deadbeef"),
          !verifyInstanceHMAC(token: "", challenge: "abc", gotProof: expectedMAC) else {
        return fail("verifyInstanceHMAC assertions failed")
    }
    let proofFile = instanceProofFilename(for: "127.0.0.1:8080")
    guard proofFile.hasPrefix("instance-"), proofFile.hasSuffix(".json"), proofFile.count == 38 else {
        return fail("unexpected proof filename format: \(proofFile)")
    }
    let challenge = randomHexBytes(16)
    guard challenge.count == 32, hexDecode(challenge)?.count == 16 else {
        return fail("randomHexBytes(16) produced invalid hex: \(challenge)")
    }

    // 3. JSON decoding of /healthz & /api/ledger?range=24h and encoding of POST /api/logs
    let sampleHealthz = """
    {"status":"ok","version":"v3.0.0","proxy_mode":"active","effective_preset":"balanced","proxy_speed":{"dry_run":false,"proxy_mode":"active"},"metrics":{"requests_total":12,"adopted_orig_tokens_total":36000,"adopted_saved_tokens_total":12450}}
    """
    guard let healthz = try? JSONDecoder().decode(HealthzResponse.self, from: Data(sampleHealthz.utf8)),
          healthz.status == "ok",
          healthz.resolvedProxyMode == "active",
          healthz.resolvedPreset == "balanced",
          healthz.guardrailAlertsTotal == nil,
          healthz.latestGuardrailAlert == nil else {
        return fail("failed to decode legacy /healthz JSON")
    }

    let sampleHealthzWithGuardrails = """
    {"status":"ok","version":"v4.0.0","instance_id":"inst-alpha","proxy_mode":"active","effective_preset":"balanced","proxy_speed":{"dry_run":false,"proxy_mode":"active"},"guardrail_alerts_total":2,"latest_guardrail_alert":{"id":"guard-100-2","kind":"loop_detected","severity":"blocked","detail":"Repeated error 5x in 120s","timestamp":"2026-12-25T14:22:05Z"},"hourly_spend_usd":0.42,"daily_spend_usd":2.85}
    """
    guard let guardHealthz = try? JSONDecoder().decode(HealthzResponse.self, from: Data(sampleHealthzWithGuardrails.utf8)),
          guardHealthz.instanceID == "inst-alpha",
          guardHealthz.guardrailAlertsTotal == 2,
          guardHealthz.latestGuardrailAlert?.id == "guard-100-2",
          guardHealthz.latestGuardrailAlert?.kind == "loop_detected",
          guardHealthz.latestGuardrailAlert?.severity == "blocked",
          guardHealthz.latestGuardrailAlert?.detail == "Repeated error 5x in 120s" else {
        return fail("failed to decode v4.0.0 guardrail /healthz JSON")
    }

    let sampleLedger = """
    {"range":"24h","summary":{"net_saved_usd":0.0412,"pricing_configured":true},"proxy_actual":{"requests":18,"total_orig_tokens":36600,"saved_tokens":12450,"full_traffic_savings_rate_pct":34.02},"dry_run_potential":{"requests":0,"orig_tokens":0,"potential_saved_tokens":0,"potential_savings_rate_pct":0}}
    """
    guard let ledger = try? JSONDecoder().decode(LedgerResponse.self, from: Data(sampleLedger.utf8)),
          ledger.proxyActual?.savedTokens == 12450,
          abs((ledger.summary?.netSavedUSD ?? 0) - 0.0412) < 1e-9 else {
        return fail("failed to decode sample /api/ledger JSON")
    }

    let modePatch = UpdatePolicyRequest(proxyMode: "passthrough")
    guard let modeJSON = try? JSONEncoder().encode(modePatch),
          let modeObj = try? JSONSerialization.jsonObject(with: modeJSON) as? [String: Any],
          modeObj["action"] as? String == "update_policy",
          modeObj["proxy_mode"] as? String == "passthrough",
          modeObj["strategy_preset"] == nil else {
        return fail("failed to encode proxy_mode update_policy JSON")
    }
    let presetPatch = UpdatePolicyRequest(strategyPreset: "local_only")
    guard let presetJSON = try? JSONEncoder().encode(presetPatch),
          let presetObj = try? JSONSerialization.jsonObject(with: presetJSON) as? [String: Any],
          presetObj["action"] as? String == "update_policy",
          presetObj["strategy_preset"] as? String == "local_only",
          presetObj["proxy_mode"] == nil else {
        return fail("failed to encode strategy_preset update_policy JSON")
    }

    // 4. Status bar & menu formatting + client env snippets
    let defaultTarget = normalizeServeTarget(nil)
    var snap = TraySnapshot()
    snap.connection = .onlineManaged
    snap.proxyMode = "active"
    snap.strategyPreset = "balanced"
    snap.savedTokens24h = 12_400
    snap.savingsRatePct24h = 34.0
    snap.netSavedUSD24h = 0.0412
    guard formatStatusBarTitle(snapshot: snap) == "-34% · 12.4k" else {
        return fail("active title mismatch: \(formatStatusBarTitle(snapshot: snap))")
    }
    let gotStatusLine = formatStatusLine(snapshot: snap, target: defaultTarget)
    let gotSavingsLine = formatSavingsLine(snapshot: snap)
    let gotPolicyLine = formatPolicyLine(snapshot: snap)
    guard gotStatusLine == "状态：运行中 (127.0.0.1:8080)",
          gotSavingsLine == "今日已省：12,400 tok · $0.0412",
          gotPolicyLine == "模式：实时压缩 · 预设：Balanced" else {
        return fail("menu header formatting mismatch: status=\(gotStatusLine) | savings=\(gotSavingsLine) | policy=\(gotPolicyLine)")
    }

    snap.savedTokens24h = 0
    guard formatStatusBarTitle(snapshot: snap) == "Babel" else {
        return fail("idle title mismatch: \(formatStatusBarTitle(snapshot: snap))")
    }

    // Guardrail alert badge, menu line, local acknowledgment, newer-alert re-trigger, and server reset
    snap.applyGuardrailSummary(
        alertsTotal: guardHealthz.guardrailAlertsTotal,
        latestAlert: guardHealthz.latestGuardrailAlert,
        instanceID: guardHealthz.instanceID
    )
    guard snap.hasUnacknowledgedGuardrailAlert,
          formatStatusBarTitle(snapshot: snap) == "⚠ 护栏" else {
        return fail("guardrail idle title mismatch: \(formatStatusBarTitle(snapshot: snap))")
    }
    snap.savedTokens24h = 12_400
    snap.savingsRatePct24h = 34.0
    guard formatStatusBarTitle(snapshot: snap) == "⚠ 护栏 · -34% · 12.4k" else {
        return fail("guardrail active title mismatch: \(formatStatusBarTitle(snapshot: snap))")
    }
    guard let alertMenuLine = formatGuardrailAlertLine(snapshot: snap),
          alertMenuLine.contains("⚠ 护栏告警 (2)"),
          alertMenuLine.contains("[已拦截]"),
          alertMenuLine.contains("死循环检测") else {
        return fail("guardrail menu line mismatch: \(String(describing: formatGuardrailAlertLine(snapshot: snap)))")
    }
    snap.acknowledgeGuardrailAlerts()
    guard !snap.hasUnacknowledgedGuardrailAlert,
          formatStatusBarTitle(snapshot: snap) == "-34% · 12.4k",
          formatGuardrailAlertLine(snapshot: snap) == nil else {
        return fail("guardrail acknowledge did not clear badge: \(formatStatusBarTitle(snapshot: snap))")
    }
    // Same poll repeats -> remains acknowledged.
    snap.applyGuardrailSummary(
        alertsTotal: 2,
        latestAlert: guardHealthz.latestGuardrailAlert,
        instanceID: "inst-alpha"
    )
    guard !snap.hasUnacknowledgedGuardrailAlert else {
        return fail("identical acknowledged alert falsely re-triggered badge")
    }
    // Newer alert count increases -> re-triggers badge.
    snap.applyGuardrailSummary(
        alertsTotal: 3,
        latestAlert: HealthzGuardrailAlert(id: "guard-105-3", kind: "hourly_budget", severity: "warn", detail: "Spend $1.20 >= $1.00", timestamp: "2026-12-25T14:30:00Z", model: nil),
        instanceID: "inst-alpha"
    )
    guard snap.hasUnacknowledgedGuardrailAlert,
          formatStatusBarTitle(snapshot: snap) == "⚠ 护栏 · -34% · 12.4k",
          formatGuardrailAlertLine(snapshot: snap)?.contains("小时预算超限") == true else {
        return fail("newer guardrail alert did not re-trigger badge")
    }
    snap.acknowledgeGuardrailAlerts()
    // P1-7: Server resets alerts and 1 new alert arrives BEFORE next poll (total=1 < ack=3, even without id) -> MUST reset ack to 0 and trigger badge!
    snap.applyGuardrailSummary(
        alertsTotal: 1,
        latestAlert: HealthzGuardrailAlert(id: nil, kind: "loop_detected", severity: "warn", detail: "New alert after reset", timestamp: "2026-12-25T14:40:00Z", model: nil),
        instanceID: "inst-alpha"
    )
    guard snap.hasUnacknowledgedGuardrailAlert,
          snap.acknowledgedGuardrailAlertsCount == 0,
          snap.acknowledgedAlertID == nil,
          formatStatusBarTitle(snapshot: snap) == "⚠ 护栏 · -34% · 12.4k" else {
        return fail("reset + immediate new alert (total < ack) was silently swallowed")
    }
    snap.acknowledgeGuardrailAlerts()
    // P1-7: Same total (1 == ack 1) but DIFFERENT alert id -> MUST trigger badge!
    snap.applyGuardrailSummary(
        alertsTotal: 1,
        latestAlert: HealthzGuardrailAlert(id: "guard-200-1", kind: "daily_budget", severity: "warn", detail: "Reset + same count new id", timestamp: "2026-12-25T14:45:00Z", model: nil),
        instanceID: "inst-alpha"
    )
    guard snap.hasUnacknowledgedGuardrailAlert else {
        return fail("same total with new alert id did not re-trigger badge")
    }
    snap.acknowledgeGuardrailAlerts()
    guard !snap.hasUnacknowledgedGuardrailAlert,
          snap.acknowledgedAlertID == "guard-200-1" else {
        return fail("acknowledge did not record latest alert id")
    }
    // P1-7: Proxy restart changes instance_id with same total=1 (even with nil/same alert id) -> MUST reset ack and trigger badge!
    snap.applyGuardrailSummary(
        alertsTotal: 1,
        latestAlert: HealthzGuardrailAlert(id: "guard-200-1", kind: "daily_budget", severity: "blocked", detail: "Post-restart alert", timestamp: "2026-12-25T14:50:00Z", model: nil),
        instanceID: "inst-beta"
    )
    guard snap.hasUnacknowledgedGuardrailAlert,
          snap.acknowledgedGuardrailAlertsCount == 0,
          snap.acknowledgedAlertID == nil,
          snap.lastInstanceID == "inst-beta" else {
        return fail("instance_id change did not reset guardrail acknowledgment")
    }
    snap.acknowledgeGuardrailAlerts()
    snap.applyGuardrailSummary(alertsTotal: 0, latestAlert: nil, instanceID: "inst-beta")
    snap.applyGuardrailSummary(
        alertsTotal: 1,
        latestAlert: HealthzGuardrailAlert(id: "guard-300-1", kind: "daily_budget", severity: "warn", detail: "Daily budget exceeded", timestamp: "2026-12-25T15:00:00Z", model: nil),
        instanceID: "inst-beta"
    )
    guard snap.hasUnacknowledgedGuardrailAlert,
          formatStatusBarTitle(snapshot: snap) == "⚠ 护栏 · -34% · 12.4k" else {
        return fail("guardrail reset -> new alert did not trigger badge")
    }
    snap.applyGuardrailSummary(alertsTotal: 0, latestAlert: nil, instanceID: "inst-beta")

    snap.savedTokens24h = 0
    snap.proxyMode = "passthrough"
    guard formatStatusBarTitle(snapshot: snap) == "暂停" else {
        return fail("passthrough title mismatch: \(formatStatusBarTitle(snapshot: snap))")
    }
    snap.connection = .offline
    guard formatStatusBarTitle(snapshot: snap) == "离线" else {
        return fail("offline title mismatch: \(formatStatusBarTitle(snapshot: snap))")
    }

    guard ClientEnvSnippet.claudeCode.exportLine(for: defaultTarget) == "export ANTHROPIC_BASE_URL=\"http://127.0.0.1:8080\"",
          ClientEnvSnippet.openaiCodex.exportLine(for: defaultTarget) == "export OPENAI_BASE_URL=\"http://127.0.0.1:8080/v1\"",
          ClientEnvSnippet.geminiCLI.exportLine(for: defaultTarget) == "export GOOGLE_GEMINI_BASE_URL=\"http://127.0.0.1:8080\"" else {
        return fail("client env export snippet mismatch")
    }

    // 5. Template icon geometry check (lazy drawing handler; safe without WindowServer)
    let icon = makeBabelTemplateIcon()
    guard icon.isTemplate, icon.size.width == 18, icon.size.height == 18 else {
        return fail("template icon geometry mismatch")
    }

    print("BabelTray smoke-check OK (hmac=pass, addr=pass, json=pass, format=pass, icon=pass, proof=\(proofFile))")
    return 0
}

// MARK: - Entrypoint

if CommandLine.arguments.contains("--smoke-check") {
    exit(runSmokeCheck())
}

@MainActor
func launchTrayApp() {
    let app = NSApplication.shared
    let delegate = BabelTrayAppDelegate()
    app.delegate = delegate
    app.setActivationPolicy(.accessory)
    withExtendedLifetime(delegate) {
        app.run()
    }
}

MainActor.assumeIsolated {
    launchTrayApp()
}
