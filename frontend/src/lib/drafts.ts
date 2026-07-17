import { useCallback, useState } from 'react'

// Composer input staged per surface ("task:<id>" / "conv:<id>") — draft text
// and picked-but-unsent files — held at module level so it survives the
// composer unmounting: switching Dashboard views (board ⇄ chat ⇄ connectors),
// re-keyed panes. Deliberately not persisted to storage: a page
// reload starts clean.

type Setter<T> = (v: T | ((prev: T) => T)) => void

// useKeyedTransient is a drop-in useState replacement that writes through to
// `store` under `key`. When `key` changes in place (a pane handed a different
// task without remounting) the new key's saved value is swapped in rather
// than carrying state across surfaces. Values
// matching `isEmpty` are dropped from the store so cleared surfaces don't
// accumulate. `makeEmpty`/`isEmpty` must be stable (module-level) functions.
export function useKeyedTransient<T>(
  store: Map<string, T>,
  key: string,
  makeEmpty: () => T,
  isEmpty: (v: T) => boolean,
): [T, Setter<T>] {
  const [value, setValue] = useState<T>(() => store.get(key) ?? makeEmpty())
  const [prevKey, setPrevKey] = useState(key)
  if (key !== prevKey) {
    setPrevKey(key)
    setValue(store.get(key) ?? makeEmpty())
  }
  const set = useCallback<Setter<T>>((v) => {
    setValue((prev) => {
      const next = typeof v === 'function' ? (v as (p: T) => T)(prev) : v
      if (isEmpty(next)) store.delete(key)
      else store.set(key, next)
      return next
    })
  }, [store, key, makeEmpty, isEmpty])
  return [value, set]
}

const drafts = new Map<string, string>()
const emptyDraft = () => ''
const draftIsEmpty = (v: string) => !v

// useDraft holds a composer's text draft. See useAttachments (attach.tsx) for
// the staged-files counterpart.
export function useDraft(key: string): [string, Setter<string>] {
  return useKeyedTransient(drafts, key, emptyDraft, draftIsEmpty)
}
