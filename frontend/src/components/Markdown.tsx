import { Fragment, useMemo, type ElementType, type ReactNode } from 'react'
import ReactMarkdown, { type Components } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { cn } from '../lib/utils'
import { linkifyPaths, vscodeFileURL } from '../lib/vscode'

// Markdown is the renderer for agent text bubbles. Styling stays tight
// to the project's design language (no Tailwind `prose` plugin — we
// don't ship typography defaults). Code spans and fences get muted
// backgrounds so they pop against the card bg without going gaudy.
//
// When a `workdir` is passed, file paths in prose and inline code become
// vscode://file links into the local editor (daemon and browser share a
// machine in the default setup, so the paths are local).

// Inline code spans hold file paths and identifiers — long unbroken tokens.
// overflow-wrap:anywhere lets them break mid-token instead of pushing past
// the bubble edge (same for links below).
const inlineCodeCls = 'rounded bg-muted px-1 py-0.5 font-mono text-[0.9em] [overflow-wrap:anywhere]'

const components: Components = {
  h1: ({ node: _n, className, ...props }) => (
    <h1 className={cn('mt-3 mb-2 text-base font-bold first:mt-0', className)} {...props} />
  ),
  h2: ({ node: _n, className, ...props }) => (
    <h2 className={cn('mt-3 mb-1.5 text-sm font-bold first:mt-0', className)} {...props} />
  ),
  h3: ({ node: _n, className, ...props }) => (
    <h3 className={cn('mt-2.5 mb-1 text-sm font-bold first:mt-0', className)} {...props} />
  ),
  p: ({ node: _n, className, ...props }) => (
    <p className={cn('my-1.5 leading-relaxed first:mt-0 last:mb-0', className)} {...props} />
  ),
  ul: ({ node: _n, className, ...props }) => (
    <ul className={cn('my-1.5 list-disc space-y-0.5 pl-5', className)} {...props} />
  ),
  ol: ({ node: _n, className, ...props }) => (
    <ol className={cn('my-1.5 list-decimal space-y-0.5 pl-5', className)} {...props} />
  ),
  li: ({ node: _n, className, ...props }) => (
    <li className={cn('leading-relaxed', className)} {...props} />
  ),
  a: ({ node: _n, className, ...props }) => (
    <a
      className={cn('text-brand underline underline-offset-2 [overflow-wrap:anywhere] hover:text-brand/80', className)}
      target="_blank"
      rel="noopener noreferrer"
      {...props}
    />
  ),
  code: ({ node: _n, className, children, ...props }) => {
    // Inline code only — fenced blocks come through `<pre><code>` and
    // we let `pre` own the styling. react-markdown's typing puts the
    // `inline` flag on the element via a HAST AST, not a prop, so we
    // distinguish by whether `className` (= language-xxx) is present.
    const isFenced = typeof className === 'string' && className.startsWith('language-')
    if (isFenced) {
      return <code className={className} {...props}>{children}</code>
    }
    return (
      <code
        className={inlineCodeCls}
        {...props}
      >
        {children}
      </code>
    )
  },
  pre: ({ node: _n, className, ...props }) => (
    <pre
      className={cn(
        'my-2 overflow-x-auto rounded border border-border bg-muted/60 px-3 py-2 font-mono text-xs leading-relaxed',
        className,
      )}
      {...props}
    />
  ),
  blockquote: ({ node: _n, className, ...props }) => (
    <blockquote
      className={cn('my-2 border-l-2 border-border pl-3 italic text-muted-foreground', className)}
      {...props}
    />
  ),
  hr: ({ node: _n, className, ...props }) => (
    <hr className={cn('my-3 border-border', className)} {...props} />
  ),
  table: ({ node: _n, className, ...props }) => (
    <div className="my-2 overflow-x-auto">
      <table className={cn('w-full border-collapse text-xs', className)} {...props} />
    </div>
  ),
  th: ({ node: _n, className, ...props }) => (
    <th className={cn('border-b-2 border-border px-2 py-1 text-left font-bold', className)} {...props} />
  ),
  td: ({ node: _n, className, ...props }) => (
    <td className={cn('border-b border-border px-2 py-1', className)} {...props} />
  ),
  strong: ({ node: _n, className, ...props }) => (
    <strong className={cn('font-bold', className)} {...props} />
  ),
  em: ({ node: _n, className, ...props }) => (
    <em className={cn('italic', className)} {...props} />
  ),
}

// OpenPathFn resolves a transcript path reference and opens it. ref is the
// path text as it appeared (no :line); fallbackAbs is the naive resolution to
// use if the daemon can't resolve it.
export type OpenPathFn = (ref: string, fallbackAbs: string, line?: number) => void

/** Renders string children with file-path candidates turned into
 *  vscode://file anchors. Non-string children pass through untouched. */
function linkifyChildren(children: ReactNode, workdir: string, onOpenPath?: OpenPathFn): ReactNode {
  if (typeof children === 'string') {
    const tokens = linkifyPaths(children, workdir)
    if (tokens.length === 1 && typeof tokens[0] === 'string') return children
    return tokens.map((t, i) => {
      if (typeof t === 'string') return <Fragment key={i}>{t}</Fragment>
      // The ref text as printed (strip the :line suffix the token carries).
      const refPath = t.line != null ? t.raw.slice(0, t.raw.length - (`:${t.line}`).length) : t.raw
      return (
        <a
          key={i}
          href={vscodeFileURL(t.abs, t.line)}
          onClick={onOpenPath ? (e) => { e.preventDefault(); onOpenPath(refPath, t.abs, t.line) } : undefined}
          className="font-mono text-brand underline decoration-dotted underline-offset-2 [overflow-wrap:anywhere] hover:text-brand/80"
          title={`Open in VS Code — ${t.abs}`}
        >
          {t.raw}
        </a>
      )
    })
  }
  if (Array.isArray(children)) {
    return children.map((c, i) =>
      typeof c === 'string' ? <Fragment key={i}>{linkifyChildren(c, workdir, onOpenPath)}</Fragment> : c,
    )
  }
  return children
}

/** Overrides the text-bearing renderers (paragraphs, list items, table
 *  cells, inline code) to pass their string children through linkify.
 *  Fenced blocks and nested elements (links, emphasis) stay untouched. */
function makeLinkifiedComponents(workdir: string, onOpenPath?: OpenPathFn): Components {
  const wrap = (key: 'p' | 'li' | 'td') => {
    const Base = components[key] as ElementType
    return ({ children, ...props }: { children?: ReactNode }) => (
      <Base {...props}>{linkifyChildren(children, workdir, onOpenPath)}</Base>
    )
  }
  return {
    ...components,
    p: wrap('p'),
    li: wrap('li'),
    td: wrap('td'),
    code: ({ node: _n, className, children, ...props }) => {
      const isFenced = typeof className === 'string' && className.startsWith('language-')
      if (isFenced) {
        return <code className={className} {...props}>{children}</code>
      }
      return (
        <code className={inlineCodeCls} {...props}>
          {linkifyChildren(children, workdir, onOpenPath)}
        </code>
      )
    },
  }
}

export function Markdown({ children, workdir, onOpenPath }: { children: string; workdir?: string; onOpenPath?: OpenPathFn }) {
  const resolved = useMemo(
    () => (workdir ? makeLinkifiedComponents(workdir, onOpenPath) : components),
    [workdir, onOpenPath],
  )
  return (
    <ReactMarkdown remarkPlugins={[remarkGfm]} components={resolved}>
      {children}
    </ReactMarkdown>
  )
}
