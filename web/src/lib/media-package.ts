import { createZip } from "@/lib/zip";
import { getImageBlob } from "@/services/image-storage";
import { getMediaBlob } from "@/services/file-storage";
import type { CanvasExportAsset } from "@/types/canvas-export";

/** UTF-8 percent encoding keeps distinct storage IDs distinct inside an archive. */
export function packageSegment(value: string): string {
    return encodeURIComponent(value).replace(/\./g, "%2E");
}
export function downloadName(value: string): string {
    return value.replace(/[\x00-\x1f\\/:*?"<>|]/g, "_").trim() || "画布";
}

/** 同名素材共用标题时追加序号，保留扩展名不变。 */
function uniqueEntryName(name: string, used: Set<string>): string {
    if (!used.has(name)) {
        used.add(name);
        return name;
    }
    const dot = name.lastIndexOf(".");
    const stem = dot > 0 ? name.slice(0, dot) : name;
    const extension = dot > 0 ? name.slice(dot) : "";
    for (let index = 2; ; index++) {
        const candidate = `${stem} (${index})${extension}`;
        if (!used.has(candidate)) {
            used.add(candidate);
            return candidate;
        }
    }
}

export class MediaPackage {
    private readonly entries = new Map<string, BlobPart>();

    put(path: string, data: BlobPart): void {
        if (this.entries.has(path)) throw new Error(`导出文件路径重复：${path}`);
        this.entries.set(path, data);
    }

    /**
     * 第 4 位参数兼容两种调用：本地传文件名函数（1 个形参），上游 v1.9.2 传进度回调（2 个形参）。
     * 本地 onBlobError 跳过策略与上游进度回调同时保留。
     */
    async collect(
        keys: Iterable<string>,
        directory: string,
        imageKeys?: ReadonlySet<string>,
        fileNameOfOrOnProgress?: ((storageKey: string) => string) | ((completed: number, total: number) => void),
        onBlobError?: (storageKey: string, error: unknown) => void,
        onProgress?: (completed: number, total: number) => void,
    ): Promise<CanvasExportAsset[]> {
        const fourthIsProgress = typeof fileNameOfOrOnProgress === "function" && fileNameOfOrOnProgress.length >= 2;
        const nameOf = fourthIsProgress ? undefined : fileNameOfOrOnProgress as ((storageKey: string) => string) | undefined;
        const progressFromFourth = fourthIsProgress ? fileNameOfOrOnProgress as (completed: number, total: number) => void : undefined;
        const reportProgress = progressFromFourth ?? onProgress;
        const allKeys = [...new Set(keys)];
        const assets: CanvasExportAsset[] = [];
        const usedNames = new Set<string>();
        reportProgress?.(0, allKeys.length);
        let completed = 0;
        for (const storageKey of allKeys) {
            const image = imageKeys ? imageKeys.has(storageKey) : storageKey.startsWith("image:");
            let blob: Blob | null;
            try {
                blob = await (image ? getImageBlob(storageKey) : getMediaBlob(storageKey));
            } catch (error) {
                // 对象存储跨域或网络失败时由调用方决定跳过还是中断，不能拖垮整个导出。
                if (!onBlobError) throw error;
                onBlobError(storageKey, error);
                reportProgress?.(++completed, allKeys.length);
                continue;
            }
            // Cloud-backed references need not have a local blob and remain in the manifest.
            if (blob) {
                const requested = nameOf ? nameOf(storageKey) : packageSegment(storageKey);
                const path = `${directory}/${uniqueEntryName(requested, usedNames)}`;
                this.put(path, blob);
                assets.push({ path, storageKey, mimeType: blob.type || "application/octet-stream", bytes: blob.size });
            }
            reportProgress?.(++completed, allKeys.length);
        }
        return assets;
    }

    async finish(manifestPath: string, manifest: unknown): Promise<Blob> {
        this.put(manifestPath, JSON.stringify(manifest, null, 2));
        return createZip([...this.entries].map(([name, data]) => ({ name, data })));
    }
}

export function referencedStorageKeys(root: unknown): Set<string> {
    const result = new Set<string>();
    const visited = new Set<object>();
    const queue = [root];
    while (queue.length) {
        const item = queue.pop();
        if (item === null || typeof item !== "object" || visited.has(item)) continue;
        visited.add(item);
        for (const [name, child] of Object.entries(item)) {
            if (name === "storageKey" && typeof child === "string" && child.includes(":")) result.add(child);
            else if (child && typeof child === "object") queue.push(child);
        }
    }
    return result;
}
