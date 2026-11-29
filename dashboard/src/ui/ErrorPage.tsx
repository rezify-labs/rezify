import { Component, type ReactNode } from "react";

// The default for any failure the page or component does not handle itself.
export function ErrorPage({ message, retry, full }: { message?: string; retry?: () => void; full?: boolean }) {
  return (
    <div role="alert" className={`grid place-items-center px-4 ${full ? "min-h-screen" : "min-h-[60vh]"}`}>
      <div className="glass relative w-full max-w-md animate-rise overflow-hidden p-8 text-center">
        <div aria-hidden="true" className="pointer-events-none absolute -right-12 -top-12 h-40 w-40 animate-pulse rounded-full bg-ember/25 blur-3xl" />
        <div aria-hidden="true" className="pointer-events-none absolute -bottom-12 -left-12 h-40 w-40 animate-pulse rounded-full bg-pine/25 blur-3xl [animation-delay:1s]" />
        <div className="relative mx-auto mb-6 h-24 w-24 animate-float">
          <img src={`${import.meta.env.BASE_URL}mark.svg`} alt="" className="h-full w-full" />
          <span className="absolute -right-1 -top-1 grid h-8 w-8 animate-wiggle place-items-center rounded-full bg-ember text-sm font-extrabold text-white shadow-lg">!</span>
        </div>
        <h1 className="text-2xl font-extrabold tracking-tight">Something went wrong</h1>
        <p className="mt-2 text-sm font-medium text-ink/80">{message || "This part of the dashboard could not load. Your data is safe."}</p>
        <div className="mt-6 flex justify-center gap-2 text-sm font-bold">
          {retry && (
            <button onClick={retry} className="rounded-lg bg-pine px-4 py-2 text-white shadow-sm hover:bg-ink">
              Try again
            </button>
          )}
          <a href={import.meta.env.BASE_URL} className="rounded-lg border border-pine/25 bg-white/60 px-4 py-2 text-pine hover:bg-white">
            Go to overview
          </a>
        </div>
      </div>
    </div>
  );
}

type Props = { children: ReactNode; full?: boolean; onReset?: () => void };

export class ErrorBoundary extends Component<Props, { error: Error | null }> {
  state = { error: null as Error | null };
  static getDerivedStateFromError(error: Error) {
    return { error };
  }
  reset = () => {
    this.props.onReset?.();
    this.setState({ error: null });
  };
  render() {
    if (this.state.error) return <ErrorPage message={this.state.error.message} retry={this.reset} full={this.props.full} />;
    return this.props.children;
  }
}
