import { Component, type ReactNode } from "react";
import { ErrorState } from "@/components/patterns/ErrorState";

export class ErrorBoundary extends Component<{ children: ReactNode }, { failed: boolean }> {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    if (!this.state.failed) return this.props.children;
    return (
      <main className="mx-auto grid min-h-dvh max-w-2xl content-center gap-4 p-6">
        <h1 className="text-2xl font-semibold">工作台暂时无法显示</h1>
        <ErrorState
          title="页面发生异常"
          message="请重新加载工作台后继续操作."
          onRetry={() => this.setState({ failed: false })}
        />
      </main>
    );
  }
}
