import type { ComponentType } from "react";
import { preloadableLazy, preloadWhenIdle, type PreloadableComponent } from "@/lib/preloadable-lazy";

// 后台页面按需拆包；进入后台后空闲时预取全部页面代码，已加载的页面直接同步渲染，不再经过 Suspense。
// 同组页签另可按路由路径空闲预取，避免切换闪烁。

const preloaders: Array<() => Promise<unknown>> = [];
const adminRoutePreloaders = new Map<string, () => Promise<unknown>>();

// 后台路由页面都不接收 props。
type AdminPageModule = { default: ComponentType };

export function lazyAdminPage(factory: () => Promise<AdminPageModule>) {
    const page = preloadableLazy(factory);
    preloaders.push(page.preload);
    return page;
}

let preloadStarted = false;

export function preloadAdminPages() {
    if (preloadStarted) return;
    preloadStarted = true;
    preloadWhenIdle(preloaders);
}

export function registerAdminRoutePreloaders(entries: Record<string, PreloadableComponent<object>>) {
    for (const [path, component] of Object.entries(entries)) {
        adminRoutePreloaders.set(path, component.preload);
    }
}

export function preloadAdminPath(path: string): Promise<unknown> {
    const cleanPath = path.split("?")[0] || path;
    const loader = adminRoutePreloaders.get(cleanPath);
    return loader ? loader().catch(() => undefined) : Promise.resolve();
}
