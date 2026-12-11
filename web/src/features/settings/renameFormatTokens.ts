// 重命名格式 token 模型：jinja 格式 ↔ 字段流 token 的解析、序列化与预览求值

export interface RenameToken {
  type: 'field' | 'text' | 'raw'
  value: string
  /** 完整 jinja 表达式（含 {{}}，如 {{(season|string).zfill(2)}}），简单字段为空 */
  expr?: string
  /** 可选块条件表达式（来自 {% if cond %}），空表示必选 */
  cond?: string
}

const KEYWORD_IDENTIFIERS = new Set(['true', 'false', 'none', 'and', 'or', 'not', 'in', 'is', 'if', 'else'])

/** 在引号外查找标签结束符（}} / %} / #}），避免字符串字面量内包含花括号导致截断。 */
function findTagEnd(input: string, from: number, closeDelim: '}}' | '%}' | '#}'): number {
  let quote: '"' | "'" | null = null
  let escaped = false
  for (let i = from; i <= input.length - closeDelim.length; i++) {
    const ch = input[i]
    if (quote) {
      if (escaped) {
        escaped = false
      } else if (ch === '\\') {
        escaped = true
      } else if (ch === quote) {
        quote = null
      }
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      continue
    }
    if (input.startsWith(closeDelim, i)) {
      return i
    }
  }
  return -1
}

/** 将引号内的字符串字面量替换为空格，保留外部结构供标识符与顶层运算符扫描。 */
function maskStringLiterals(expr: string): string {
  let out = ''
  let quote: '"' | "'" | null = null
  let escaped = false
  for (let i = 0; i < expr.length; i++) {
    const ch = expr[i]
    if (quote) {
      out += ' '
      if (escaped) {
        escaped = false
      } else if (ch === '\\') {
        escaped = true
      } else if (ch === quote) {
        quote = null
      }
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      out += ' '
      continue
    }
    out += ch
  }
  return out
}

/** 仅在引号外且括号深度为 0 时按单字符分隔符拆分表达式。 */
function splitTopLevel(expr: string, delimiter: string): string[] {
  const parts: string[] = []
  let start = 0
  let depth = 0
  let quote: '"' | "'" | null = null
  let escaped = false
  for (let i = 0; i < expr.length; i++) {
    const ch = expr[i]
    if (quote) {
      if (escaped) {
        escaped = false
      } else if (ch === '\\') {
        escaped = true
      } else if (ch === quote) {
        quote = null
      }
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      continue
    }
    if (ch === '(' || ch === '[' || ch === '{') {
      depth++
      continue
    }
    if (ch === ')' || ch === ']' || ch === '}') {
      if (depth > 0) depth--
      continue
    }
    if (depth === 0 && expr.startsWith(delimiter, i)) {
      parts.push(expr.slice(start, i))
      start = i + delimiter.length
      i += delimiter.length - 1
    }
  }
  parts.push(expr.slice(start))
  return parts
}

/** 仅在引号外且括号深度为 0 时按单词关键字（如 or / and）拆分表达式。 */
function splitTopLevelKeyword(expr: string, keyword: string): string[] {
  const parts: string[] = []
  let start = 0
  let depth = 0
  let quote: '"' | "'" | null = null
  let escaped = false
  const kwLen = keyword.length

  const isIdentChar = (ch: string | undefined) => Boolean(ch && /[A-Za-z0-9_]/.test(ch))

  for (let i = 0; i < expr.length; i++) {
    const ch = expr[i]
    if (quote) {
      if (escaped) {
        escaped = false
      } else if (ch === '\\') {
        escaped = true
      } else if (ch === quote) {
        quote = null
      }
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      continue
    }
    if (ch === '(' || ch === '[' || ch === '{') {
      depth++
      continue
    }
    if (ch === ')' || ch === ']' || ch === '}') {
      if (depth > 0) depth--
      continue
    }
    if (
      depth === 0 &&
      expr.slice(i, i + kwLen) === keyword &&
      !isIdentChar(expr[i - 1]) &&
      !isIdentChar(expr[i + kwLen])
    ) {
      parts.push(expr.slice(start, i))
      start = i + kwLen
      i += kwLen - 1
    }
  }
  parts.push(expr.slice(start))
  return parts
}

/** 解码单/双引号字符串字面量，非字符串字面量返回 null。 */
function parseStringLiteral(raw: string): string | null {
  const trimmed = raw.trim()
  if (trimmed.length < 2) return null
  const quote = trimmed[0]
  if ((quote !== '"' && quote !== "'") || trimmed[trimmed.length - 1] !== quote) return null
  let out = ''
  let escaped = false
  for (let i = 1; i < trimmed.length - 1; i++) {
    const ch = trimmed[i]
    if (escaped) {
      if (ch === 'n') out += '\n'
      else if (ch === 't') out += '\t'
      else if (ch === 'r') out += '\r'
      else out += ch
      escaped = false
      continue
    }
    if (ch === '\\') {
      escaped = true
      continue
    }
    if (ch === quote) {
      // 中间出现了未转义同引号，说明并非单一完整字面量（如 `"a" ~ "b"`）
      return null
    }
    out += ch
  }
  return escaped ? null : out
}

/** 去除首尾成对包裹整个表达式的外层括号。 */
function unwrapOuterParens(expr: string): string {
  let current = expr.trim()
  while (current.startsWith('(') && current.endsWith(')')) {
    let depth = 0
    let quote: '"' | "'" | null = null
    let escaped = false
    let wrapsWhole = true
    for (let i = 0; i < current.length; i++) {
      const ch = current[i]
      if (quote) {
        if (escaped) {
          escaped = false
        } else if (ch === '\\') {
          escaped = true
        } else if (ch === quote) {
          quote = null
        }
        continue
      }
      if (ch === '"' || ch === "'") {
        quote = ch
        continue
      }
      if (ch === '(') depth++
      else if (ch === ')') {
        depth--
        if (depth === 0 && i < current.length - 1) {
          wrapsWhole = false
          break
        }
      }
    }
    if (!wrapsWhole) break
    current = current.slice(1, -1).trim()
  }
  return current
}

/** 从 Jinja 表达式主体提取用于积木展示的根字段名，跳过字符串字面量与过滤器名称。 */
function extractRootVar(body: string): string {
  const segments = splitTopLevel(body, '|')
  // 优先从管道首段（数据源）提取非关键字标识符
  const headMasked = maskStringLiterals(segments[0] ?? '')
  for (const match of headMasked.matchAll(/\b([A-Za-z_]\w*)\b/g)) {
    if (!KEYWORD_IDENTIFIERS.has(match[1].toLowerCase())) {
      return match[1]
    }
  }
  // 首段为字面量（如 "%02d"|format(season|int)）时，从过滤器参数内部提取变量
  for (const seg of segments.slice(1)) {
    const trimmed = seg.trim()
    const openIdx = trimmed.indexOf('(')
    if (openIdx === -1) continue
    const argsMasked = maskStringLiterals(trimmed.slice(openIdx + 1))
    for (const match of argsMasked.matchAll(/\b([A-Za-z_]\w*)\b/g)) {
      if (!KEYWORD_IDENTIFIERS.has(match[1].toLowerCase())) {
        return match[1]
      }
    }
  }
  return body.trim()
}

/** 推入文本片段：顶层（无条件）文本中的 `/` 独立拆分为目录分隔符 token，保证多级目录准确分层 */
function pushTextTokens(tokens: RenameToken[], text: string, cond?: string) {
  if (!text) return
  if (cond || !text.includes('/')) {
    tokens.push({ type: 'text', value: text, cond })
    return
  }
  for (const part of text.split(/(\/)/)) {
    if (part) tokens.push({ type: 'text', value: part })
  }
}

/** 扫描不含顶层控制语句的片段，解析 {{...}} 表达式与纯文本（引号感知，支持字面量含花括号）。 */
function parseInnerTokens(fragment: string, cond?: string): RenameToken[] {
  const tokens: RenameToken[] = []
  let pos = 0
  let textStart = 0

  while (pos < fragment.length) {
    const openIdx = fragment.indexOf('{{', pos)
    if (openIdx === -1) break
    const closeIdx = findTagEnd(fragment, openIdx + 2, '}}')
    if (closeIdx === -1) break

    if (openIdx > textStart) {
      pushTextTokens(tokens, fragment.slice(textStart, openIdx), cond)
    }

    const raw = fragment.slice(openIdx, closeIdx + 2)
    const trimLeft = raw.startsWith('{{-')
    const trimRight = raw.endsWith('-}}')
    const innerRaw = raw.slice(trimLeft ? 3 : 2, raw.length - (trimRight ? 3 : 2))
    const body = innerRaw.trim()

    // 仅纯无空白修饰的标准 {{var}} 视为简单字段 token；保留空白/修饰符表达式走 expr 确保无损
    if (!trimLeft && !trimRight && innerRaw === body && /^\w+$/.test(body)) {
      tokens.push({ type: 'field', value: body, cond })
    } else if (body) {
      const root = extractRootVar(body)
      tokens.push({ type: 'field', value: root, expr: raw, cond })
    } else {
      tokens.push({ type: 'raw', value: raw, cond })
    }

    pos = closeIdx + 2
    textStart = pos
  }

  if (textStart < fragment.length) {
    pushTextTokens(tokens, fragment.slice(textStart), cond)
  }
  return tokens
}

interface JinjaStatement {
  kind: 'if' | 'elif' | 'else' | 'endif' | 'other'
  start: number
  end: number
  raw: string
  body: string
  trimLeft: boolean
  trimRight: boolean
  cond?: string
}

/** 在给定起始位置读取一个 {% ... %} 语句标签。 */
function readStatementAt(fmt: string, start: number): JinjaStatement | null {
  if (!fmt.startsWith('{%', start)) return null
  const closeIdx = findTagEnd(fmt, start + 2, '%}')
  if (closeIdx === -1) return null
  const end = closeIdx + 2
  const raw = fmt.slice(start, end)
  const trimLeft = raw.startsWith('{%-')
  const trimRight = raw.endsWith('-%}')
  const body = raw.slice(trimLeft ? 3 : 2, raw.length - (trimRight ? 3 : 2)).trim()

  if (body.startsWith('if') && body.length > 2 && /\s/.test(body[2])) {
    const cond = body.slice(2).trim()
    if (cond) return { kind: 'if', start, end, raw, body, trimLeft, trimRight, cond }
  }
  if (body.startsWith('elif') && body.length > 4 && /\s/.test(body[4])) {
    const cond = body.slice(4).trim()
    if (cond) return { kind: 'elif', start, end, raw, body, trimLeft, trimRight, cond }
  }
  if (body === 'else') {
    return { kind: 'else', start, end, raw, body, trimLeft, trimRight }
  }
  if (body === 'endif') {
    return { kind: 'endif', start, end, raw, body, trimLeft, trimRight }
  }
  return { kind: 'other', start, end, raw, body, trimLeft, trimRight }
}

interface MatchedIfBlock {
  start: number
  end: number
  openStmt: JinjaStatement
  closeStmt: JinjaStatement
  hasNestedIf: boolean
  hasBranch: boolean
  branches: Array<{ cond: string | null; body: string }>
}

/** 从 {% if ... %} 起始位置按嵌套深度精确配对到对应的 {% endif %}。 */
function matchIfBlock(fmt: string, ifStmt: JinjaStatement): MatchedIfBlock | null {
  let pos = ifStmt.end
  let depth = 1
  let hasNestedIf = false
  let hasBranch = false
  const branches: Array<{ cond: string | null; body: string }> = []
  let currentCond: string | null = ifStmt.cond ?? ''
  let branchStart = ifStmt.end

  while (pos < fmt.length) {
    const nextStmtIdx = fmt.indexOf('{%', pos)
    const nextExprIdx = fmt.indexOf('{{', pos)
    const nextCommentIdx = fmt.indexOf('{#', pos)

    // 先跳过字符串/表达式/注释中的伪标签
    let earliest = -1
    let earliestType: 'stmt' | 'expr' | 'comment' | null = null
    if (nextStmtIdx !== -1 && (earliest === -1 || nextStmtIdx < earliest)) {
      earliest = nextStmtIdx
      earliestType = 'stmt'
    }
    if (nextExprIdx !== -1 && (earliest === -1 || nextExprIdx < earliest)) {
      earliest = nextExprIdx
      earliestType = 'expr'
    }
    if (nextCommentIdx !== -1 && (earliest === -1 || nextCommentIdx < earliest)) {
      earliest = nextCommentIdx
      earliestType = 'comment'
    }

    if (earliest === -1 || earliestType === null) return null

    if (earliestType === 'expr') {
      const end = findTagEnd(fmt, earliest + 2, '}}')
      if (end === -1) return null
      pos = end + 2
      continue
    }
    if (earliestType === 'comment') {
      const end = findTagEnd(fmt, earliest + 2, '#}')
      if (end === -1) return null
      pos = end + 2
      continue
    }

    const stmt = readStatementAt(fmt, earliest)
    if (!stmt) return null

    if (stmt.kind === 'if') {
      depth++
      hasNestedIf = true
    } else if (stmt.kind === 'elif' || stmt.kind === 'else') {
      if (depth === 1) {
        hasBranch = true
        branches.push({ cond: currentCond, body: fmt.slice(branchStart, stmt.start) })
        currentCond = stmt.kind === 'elif' ? (stmt.cond ?? '') : null
        branchStart = stmt.end
      }
    } else if (stmt.kind === 'endif') {
      depth--
      if (depth === 0) {
        branches.push({ cond: currentCond, body: fmt.slice(branchStart, stmt.start) })
        return {
          start: ifStmt.start,
          end: stmt.end,
          openStmt: ifStmt,
          closeStmt: stmt,
          hasNestedIf,
          hasBranch,
          branches,
        }
      }
    }

    pos = stmt.end
  }

  return null
}

/** 扫描出字符串中下一个顶层特殊标签（{% / {{ / {#）的位置与类型。 */
function findNextTag(fmt: string, from: number): { index: number; type: 'stmt' | 'expr' | 'comment' } | null {
  const s = fmt.indexOf('{%', from)
  const e = fmt.indexOf('{{', from)
  const c = fmt.indexOf('{#', from)
  let best = -1
  let type: 'stmt' | 'expr' | 'comment' | null = null
  if (s !== -1 && (best === -1 || s < best)) {
    best = s
    type = 'stmt'
  }
  if (e !== -1 && (best === -1 || e < best)) {
    best = e
    type = 'expr'
  }
  if (c !== -1 && (best === -1 || c < best)) {
    best = c
    type = 'comment'
  }
  return type ? { index: best, type } : null
}

/** 判断简单条件块是否以标准空格形式书写，确保序列化可 100% 原样往返。 */
function isCanonicalSimpleIfBlock(block: MatchedIfBlock): boolean {
  if (block.hasNestedIf || block.hasBranch) return false
  if (block.openStmt.trimLeft || block.openStmt.trimRight) return false
  if (block.closeStmt.trimLeft || block.closeStmt.trimRight) return false
  const cond = block.openStmt.cond
  if (!cond) return false
  const body = block.branches[0]?.body ?? ''
  if (!body) return false
  return block.openStmt.raw === `{% if ${cond} %}` && block.closeStmt.raw === '{% endif %}'
}

/** 把 jinja 格式解析为字段流 token（支持嵌套 if / elif / else / 复合条件 / 含花括号字面量，并保证无损往返） */
export function parseFormat(fmt: string): RenameToken[] {
  const tokens: RenameToken[] = []
  let pos = 0
  let plainStart = 0

  const flushPlain = (end: number) => {
    if (end > plainStart) {
      tokens.push(...parseInnerTokens(fmt.slice(plainStart, end)))
    }
  }

  while (pos < fmt.length) {
    const next = findNextTag(fmt, pos)
    if (!next) break

    if (next.type === 'expr') {
      const end = findTagEnd(fmt, next.index + 2, '}}')
      if (end === -1) break
      pos = end + 2
      continue
    }

    if (next.type === 'comment') {
      const end = findTagEnd(fmt, next.index + 2, '#}')
      if (end === -1) break
      flushPlain(next.index)
      tokens.push({ type: 'raw', value: fmt.slice(next.index, end + 2) })
      pos = end + 2
      plainStart = pos
      continue
    }

    // 处理 {% ... %} 控制语句
    const stmt = readStatementAt(fmt, next.index)
    if (!stmt) break

    if (stmt.kind === 'if') {
      const block = matchIfBlock(fmt, stmt)
      if (block) {
        flushPlain(block.start)
        const body = block.branches[0]?.body ?? ''
        // 仅当单层无分支、非空、标准空格且内部不含其它 {% 语句或注释时拆为条件积木组
        const hasInnerControl = body.includes('{%') || body.includes('{#')
        if (isCanonicalSimpleIfBlock(block) && !hasInnerControl) {
          tokens.push(...parseInnerTokens(body, block.openStmt.cond))
        } else {
          tokens.push({ type: 'raw', value: fmt.slice(block.start, block.end) })
        }
        pos = block.end
        plainStart = pos
        continue
      }
    }

    // 未闭合 if 或其它顶层语句（如 {% set %}）：作为 raw 块原样保留
    flushPlain(stmt.start)
    tokens.push({ type: 'raw', value: stmt.raw })
    pos = stmt.end
    plainStart = pos
  }

  flushPlain(fmt.length)
  return tokens.filter(token => token.type !== 'text' || token.value !== '')
}

/** 字段流序列化回 jinja 格式 */
export function serializeTokens(tokens: RenameToken[]): string {
  const parts: string[] = []
  let i = 0
  while (i < tokens.length) {
    const token = tokens[i]
    if (token.cond) {
      // 收集同一条件的连续 token 为一个 if 块
      const group: RenameToken[] = []
      while (i < tokens.length && tokens[i].cond === token.cond) {
        group.push(tokens[i])
        i++
      }
      const inner = group
        .map(item => (item.type === 'field' ? (item.expr ?? `{{${item.value}}}`) : item.value))
        .join('')
      parts.push(`{% if ${token.cond} %}${inner}{% endif %}`)
    } else {
      parts.push(token.type === 'field' ? (token.expr ?? `{{${token.value}}}`) : token.value)
      i++
    }
  }
  return parts.join('')
}

/** 去掉外层 {{}} 及首尾空白 */
function stripBraces(value: string): string {
  let body = value.trim()
  if (body.startsWith('{{-')) body = body.slice(3)
  else if (body.startsWith('{{')) body = body.slice(2)
  if (body.endsWith('-}}')) body = body.slice(0, -3)
  else if (body.endsWith('}}')) body = body.slice(0, -2)
  return body.trim()
}

/** 表达式去掉外层 {{}} 后的主体，简单字段返回空串 */
export function exprBody(token: RenameToken): string {
  return token.expr ? stripBraces(token.expr) : ''
}

/** 修改字段 token 的表达式主体；空主体或与字段名相同时退化为简单字段 */
export function setTokenExpr(token: RenameToken, body: string) {
  const trimmed = stripBraces(body)
  if (!trimmed || trimmed === token.value) {
    token.expr = undefined
    return
  }
  token.expr = `{{${trimmed}}}`
  token.value = extractRootVar(trimmed) || token.value
}

/**
 * 把第 index 个字段 token 换成新字段。
 * 表达式中的原变量名一并替换；若所在可选块以原字段为条件（如 {% if year %} ({{year}}){% endif %}），
 * 整个连续块的条件也跟着换，避免块被拆散。
 */
export function replaceTokenField(tokens: RenameToken[], index: number, key: string) {
  const token = tokens[index]
  if (!token || token.type !== 'field' || token.value === key) return
  const old = token.value
  if (token.expr) token.expr = token.expr.replace(new RegExp(`\\b${old}\\b`, 'g'), key)
  token.value = key
  if (token.cond !== old) return
  let start = index
  while (start > 0 && tokens[start - 1].cond === old) start--
  for (let i = start; i < tokens.length && tokens[i].cond === old; i++) tokens[i].cond = key
}

/** 将类似 `(season|string).zfill(2)` 或 `title.upper()` 的尾部链式方法调用拆出。 */
function splitTrailingMethods(expr: string): { base: string; methods: string[] } {
  const methods: string[] = []
  let current = expr.trim()

  while (current.endsWith(')')) {
    // 反向匹配尾部 `.<ident>(...)`
    let depth = 0
    let quote: '"' | "'" | null = null
    let openParen = -1
    for (let i = current.length - 1; i >= 0; i--) {
      const ch = current[i]
      if (quote) {
        if (ch === quote) {
          let slashes = 0
          for (let j = i - 1; j >= 0 && current[j] === '\\'; j--) slashes++
          if (slashes % 2 === 0) quote = null
        }
        continue
      }
      if (ch === '"' || ch === "'") {
        quote = ch
        continue
      }
      if (ch === ')') depth++
      else if (ch === '(') {
        depth--
        if (depth === 0) {
          openParen = i
          break
        }
      }
    }
    if (openParen <= 0) break

    const prefix = current.slice(0, openParen)
    const dotMatch = prefix.match(/\.([A-Za-z_]\w*)$/)
    if (!dotMatch || dotMatch.index === undefined) break

    const methodName = dotMatch[1]
    const methodArgs = current.slice(openParen)
    methods.unshift(`${methodName}${methodArgs}`)
    current = prefix.slice(0, dotMatch.index).trim()
  }

  return { base: current, methods }
}

/** 对字符串执行 printf 风格 `%` 格式化（支持 `%02d` / `%d` / `%s` / `%%`）。 */
function formatPrintf(template: string, args: string[]): string {
  let argIndex = 0
  return template.replace(/%(%|([0 ]?)(\d*)([dsf]))/g, (full, spec, padChar, widthStr, conv) => {
    if (spec === '%') return '%'
    const rawVal = args[argIndex++] ?? ''
    if (conv === 'd') {
      const num = parseInt(rawVal, 10)
      const safeNum = Number.isNaN(num) ? 0 : num
      const negative = safeNum < 0
      const digits = String(Math.abs(safeNum))
      const width = widthStr ? Number(widthStr) : 0
      const pad = padChar === '0' ? '0' : ' '
      if (negative && pad === '0') {
        return `-${digits.padStart(Math.max(0, width - 1), '0')}`
      }
      const signed = negative ? `-${digits}` : digits
      return width > signed.length ? signed.padStart(width, pad) : signed
    }
    if (conv === 's') {
      const width = widthStr ? Number(widthStr) : 0
      return width > rawVal.length ? rawVal.padStart(width, ' ') : rawVal
    }
    if (conv === 'f') {
      const num = parseFloat(rawVal)
      return Number.isNaN(num) ? '0' : String(num)
    }
    return full
  })
}

/** 应用单个过滤器或字符串方法。 */
function applyFilter(value: string, filterSpec: string, data: Record<string, string>): string {
  const trimmed = filterSpec.trim()
  if (!trimmed || trimmed === 'string') return value
  if (trimmed === 'int') return String(parseInt(value, 10) || 0)
  if (trimmed === 'upper') return value.toUpperCase()
  if (trimmed === 'lower') return value.toLowerCase()
  if (trimmed === 'trim' || trimmed === 'strip') return value.trim()
  if (trimmed === 'title') return value.replace(/\b\w/g, ch => ch.toUpperCase())

  const callMatch = trimmed.match(/^([A-Za-z_]\w*)\(([\s\S]*)\)$/)
  if (!callMatch) return value

  const name = callMatch[1]
  const rawArgs = callMatch[2].trim()
  const args = rawArgs ? splitTopLevel(rawArgs, ',').map(item => item.trim()) : []

  if (name === 'zfill' && args.length >= 1) {
    const width = Number(evalExprBody(args[0], data))
    return Number.isFinite(width) && width > 0 ? value.padStart(width, '0') : value
  }
  if (name === 'default' || name === 'd') {
    if (!value && args.length >= 1) {
      return evalExprBody(args[0], data)
    }
    return value
  }
  if (name === 'replace' && args.length >= 2) {
    const fromStr = evalExprBody(args[0], data)
    const toStr = evalExprBody(args[1], data)
    if (!fromStr) return value
    return value.split(fromStr).join(toStr)
  }
  if (name === 'format') {
    const evaluatedArgs = args.map(arg => evalExprBody(arg, data))
    return formatPrintf(value, evaluatedArgs)
  }
  if ((name === 'strip' || name === 'trim') && args.length >= 1) {
    const chars = evalExprBody(args[0], data)
    if (!chars) return value.trim()
    const escapedChars = chars.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    return value.replace(new RegExp(`^[${escapedChars}]+|[${escapedChars}]+$`, 'g'), '')
  }

  return value
}

/** 对不含外层 {{}} 的表达式主体求值。 */
function evalExprBody(expr: string, data: Record<string, string>): string {
  const trimmed = expr.trim()
  if (!trimmed) return ''

  // 处理顶层三元条件表达式：A if cond else B
  const ifParts = splitTopLevelKeyword(trimmed, 'if')
  if (ifParts.length === 2) {
    const elseParts = splitTopLevelKeyword(ifParts[1], 'else')
    const condOk = evalCondition(elseParts[0] ?? '', data)
    if (condOk) return evalExprBody(ifParts[0] ?? '', data)
    return elseParts.length >= 2 ? evalExprBody(elseParts[1] ?? '', data) : ''
  }

  // 处理顶层 Jinja 字符串拼接 `~`
  const concatParts = splitTopLevel(trimmed, '~')
  if (concatParts.length > 1) {
    return concatParts.map(part => evalExprBody(part, data)).join('')
  }

  // 处理顶层逻辑或回退（如 `videoFormat or "SD"`）
  const orParts = splitTopLevelKeyword(trimmed, 'or')
  if (orParts.length > 1) {
    for (const part of orParts) {
      const evaluated = evalExprBody(part, data)
      if (evaluated) return evaluated
    }
    return ''
  }

  // 拆管道过滤器链（引号外且括号外）
  const pipeSegments = splitTopLevel(trimmed, '|').map(seg => seg.trim())
  const head = pipeSegments[0] ?? ''

  // 先处理首段尾部链式方法调用，如 (season|string).zfill(2) 或 title.upper()
  const { base, methods } = splitTrailingMethods(head)
  const unwrappedBase = unwrapOuterParens(base)

  let value: string
  const literal = parseStringLiteral(unwrappedBase)
  if (literal !== null) {
    value = literal
  } else if (/^-?\d+(?:\.\d+)?$/.test(unwrappedBase)) {
    value = unwrappedBase
  } else if (/^(?:true|false|none)$/i.test(unwrappedBase)) {
    value = ''
  } else if (unwrappedBase !== base || unwrappedBase.includes('|') || unwrappedBase.includes('~')) {
    value = evalExprBody(unwrappedBase, data)
  } else if (/^\w+$/.test(unwrappedBase)) {
    value = data[unwrappedBase] ?? ''
  } else {
    value = ''
  }

  for (const method of methods) {
    value = applyFilter(value, method, data)
  }
  for (const filter of pipeSegments.slice(1)) {
    value = applyFilter(value, filter, data)
  }
  return value
}

/** 求值 jinja 条件表达式（支持 and / or / not / 括号 / == / != / 变量真值），用于预览。 */
export function evalCondition(condExpr: string, data: Record<string, string>): boolean {
  const trimmed = unwrapOuterParens(condExpr)
  if (!trimmed) return false

  // 最低优先级：or
  const orParts = splitTopLevelKeyword(trimmed, 'or')
  if (orParts.length > 1) {
    return orParts.some(part => evalCondition(part, data))
  }

  // 次低优先级：and
  const andParts = splitTopLevelKeyword(trimmed, 'and')
  if (andParts.length > 1) {
    return andParts.every(part => evalCondition(part, data))
  }

  // 前缀一元：not
  const notMatch = trimmed.match(/^not\b([\s\S]*)$/)
  if (notMatch) {
    return !evalCondition(notMatch[1], data)
  }

  // 相等 / 不等比较
  const neqParts = splitTopLevel(trimmed, '!=')
  if (neqParts.length === 2) {
    return evalExprBody(neqParts[0], data) !== evalExprBody(neqParts[1], data)
  }
  const eqParts = splitTopLevel(trimmed, '==')
  if (eqParts.length === 2) {
    return evalExprBody(eqParts[0], data) === evalExprBody(eqParts[1], data)
  }

  const lower = trimmed.toLowerCase()
  if (lower === 'true') return true
  if (lower === 'false' || lower === 'none') return false

  return Boolean(evalExprBody(trimmed, data))
}

/** 求值 jinja 表达式（支持根变量 + 常见过滤器链），用于预览 */
export function evalExpr(rawExpr: string, data: Record<string, string>): string {
  const body = stripBraces(rawExpr)
  return evalExprBody(body, data)
}

/** 内部递归求值 Jinja2 模板文本（不做路径连接符规整，供嵌套块递归复用）。 */
function renderFormatRaw(fmt: string, data: Record<string, string>): string {
  const out: string[] = []
  let pos = 0

  while (pos < fmt.length) {
    const next = findNextTag(fmt, pos)
    if (!next) {
      out.push(fmt.slice(pos))
      break
    }

    if (next.index > pos) {
      out.push(fmt.slice(pos, next.index))
    }

    if (next.type === 'comment') {
      const end = findTagEnd(fmt, next.index + 2, '#}')
      if (end === -1) break
      pos = end + 2
      continue
    }

    if (next.type === 'expr') {
      const end = findTagEnd(fmt, next.index + 2, '}}')
      if (end === -1) {
        // 未闭合的 {{，忽略残片避免把半截源码泄漏到预览
        break
      }
      const rawExpr = fmt.slice(next.index, end + 2)
      out.push(evalExpr(rawExpr, data))
      pos = end + 2
      continue
    }

    const stmt = readStatementAt(fmt, next.index)
    if (!stmt) break

    if (stmt.kind === 'if') {
      const block = matchIfBlock(fmt, stmt)
      if (!block) {
        // 未闭合的 {% if ... %}，跳过该语句标签继续容错渲染
        pos = stmt.end
        continue
      }
      for (const branch of block.branches) {
        if (branch.cond === null || evalCondition(branch.cond, data)) {
          out.push(renderFormatRaw(branch.body, data))
          break
        }
      }
      pos = block.end
      continue
    }

    // 其它控制语句（如孤立 {% endif %} / {% else %} / {% set %}）：静默跳过不泄漏源码
    pos = stmt.end
  }

  return out.join('')
}

/** 对文件名主干做与后端 _normalize_rendered_segment 一致的连接符规整（不影响用户手打双空格）。 */
function normalizePreviewFileSegment(segment: string): string {
  const dot = segment.lastIndexOf('.')
  const hasExt = dot > 0 && !segment.slice(dot).endsWith(' ')
  const stem = hasExt ? segment.slice(0, dot) : segment
  const ext = hasExt ? segment.slice(dot) : ''
  const normalizedStem = stem.replace(/ - \.(?=[^.\s])/g, ' - ').replace(/ - -(?=[^-\s])/g, ' - ')
  return `${normalizedStem}${ext}`
}

/** 递归渲染 Jinja2 模板预览文本（完整支持嵌套 if/elif/else、复合条件、注释与过滤器，不泄漏控制语句）。 */
export function renderFormatPreview(fmt: string, data: Record<string, string>): string {
  const rendered = renderFormatRaw(fmt, data)
  const slashIdx = rendered.lastIndexOf('/')
  if (slashIdx === -1) return normalizePreviewFileSegment(rendered)
  return `${rendered.slice(0, slashIdx + 1)}${normalizePreviewFileSegment(rendered.slice(slashIdx + 1))}`
}
