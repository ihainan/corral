import {
  Component,
  lazy,
  Suspense,
  type ComponentProps,
  type ComponentType,
  type LazyExoticComponent,
  type ReactNode,
} from 'react'

export type RetryableLazy<T extends ComponentType<any>> = ComponentType<ComponentProps<T>> & {
  reset: () => void
}

/**
 * Wraps React.lazy so a chunk load failure keeps the same rejected lazy handle
 * during Suspense error propagation (letting LazyChunkBoundary catch it on the
 * very first failure instead of infinite-retrying on re-render), and exposes
 * `.reset()` to clear the failed handle only after the boundary catches it so
 * the next user-initiated open retries the dynamic import cleanly.
 */
export function lazyRetry<T extends ComponentType<any>>(
  load: () => Promise<{ default: T }>,
): RetryableLazy<T> {
  let inner: LazyExoticComponent<T> | null = null
  const Wrapper = ((props: ComponentProps<T>) => {
    if (!inner) inner = lazy(load)
    const Inner = inner
    return <Inner {...props} />
  }) as RetryableLazy<T>
  Wrapper.reset = () => {
    inner = null
  }
  return Wrapper
}

export class LazyChunkBoundary extends Component<
  {
    reset?: () => void
    onError?: (err: unknown) => void
    errorFallback?: ReactNode
    children: ReactNode
  },
  { failed: boolean }
> {
  state = { failed: false }
  static getDerivedStateFromError() {
    return { failed: true }
  }
  componentDidCatch(err: unknown) {
    this.props.reset?.()
    this.props.onError?.(err)
  }
  render() {
    return this.state.failed ? (this.props.errorFallback ?? null) : this.props.children
  }
}

export function LazyDialogSlot({
  fallback = null,
  errorFallback = null,
  reset,
  onError,
  children,
}: {
  fallback?: ReactNode
  errorFallback?: ReactNode
  reset?: () => void
  onError?: (err: unknown) => void
  children: ReactNode
}) {
  return (
    <LazyChunkBoundary reset={reset} onError={onError} errorFallback={errorFallback}>
      <Suspense fallback={fallback}>{children}</Suspense>
    </LazyChunkBoundary>
  )
}
