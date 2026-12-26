import { Component, type ErrorInfo, type ReactNode } from "react";
import { Button } from "../ui/Button";

interface Props {
  /** What failed, as staff know it. One failing part must not take the queue with it. */
  name: string;
  children: ReactNode;
}

interface State {
  hasError: boolean;
  errorName: string;
}

export class ErrorBoundary extends Component<Props, State> {
  override state: State = { hasError: false, errorName: "" };

  static getDerivedStateFromError(error: Error): State {
    return { hasError: true, errorName: error.name || "RenderError" };
  }

  override componentDidCatch(error: Error, info: ErrorInfo): void {
    console.error("console_render_error", {
      name: error.name,
      componentStackLines: info.componentStack?.split("\n").slice(0, 4).join(" | ") ?? "",
    });
  }

  override render(): ReactNode {
    if (!this.state.hasError) return this.props.children;
    return (
      <div role="alert" className="console-card rounded-xl border border-t-red bg-panel">
        <p className="text-lg font-bold text-ink">{this.props.name} paused</p>
        <p className="mt-2 max-w-[75ch] text-muted">
          This part of the page could not be shown ({this.state.errorName}). The fault is on this
          screen only and does not stop dispatch.
        </p>
        <div className="mt-4 flex flex-wrap gap-2">
          <Button
            variant="primary"
            onClick={() => this.setState({ hasError: false, errorName: "" })}
          >
            Retry
          </Button>
          <Button onClick={() => window.location.reload()}>Reload console</Button>
        </div>
      </div>
    );
  }
}
