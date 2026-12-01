import { Component, type ErrorInfo, type ReactNode } from 'react';

interface Props {
  resetKey: string;
  children: ReactNode;
}

interface State {
  error: Error | null;
}

export class ErrorBoundary extends Component<Props, State> {
  state: State = { error: null };

  static getDerivedStateFromError(error: Error): State {
    return { error };
  }

  componentDidUpdate(prevProps: Props) {
    if (prevProps.resetKey !== this.props.resetKey && this.state.error) {
      this.setState({ error: null });
    }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('View render error:', error, info.componentStack);
  }

  render() {
    if (this.state.error) {
      return (
        <div
          className="rounded-xl border p-6 text-sm"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--danger)' }}
        >
          <div className="font-semibold text-red-400">View encountered an unexpected error</div>
          <pre className="font-mono-code mt-2 overflow-auto text-xs" style={{ color: 'var(--text-secondary)' }}>
            {this.state.error.message}
          </pre>
          <button
            type="button"
            onClick={() => this.setState({ error: null })}
            className="mt-4 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white cursor-pointer"
          >
            Retry View
          </button>
        </div>
      );
    }
    return this.props.children;
  }
}

