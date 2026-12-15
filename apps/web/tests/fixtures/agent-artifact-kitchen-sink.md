---
title: Workspace Markdown Parity Audit
author: Antigravity
status: Verified
---

# Workspace Markdown Parity (`1440x900` & `390x844`)

<!-- Internal draft note: this HTML comment must never appear visually. -->

This fixture verifies real agent artifacts across Chat, File Inspector Preview, and `/btw` asides. See [markdown.ts](file:///home/dev/kanali/apps/web/src/lib/workspace/markdown.ts#L10-L20) and [relative spec](./docs/spec.md#L4) or jump to [Verification checklist](#verification-checklist).

## Screenshot Carousel (`390x844`)

### Light and dark comparison

````carousel
![Desktop 1440 light capture](/home/dev/.gemini/antigravity-cli/brain/fixture/desktop-light.png)
<!-- slide -->
![Desktop 1440 dark capture](/home/dev/.gemini/antigravity-cli/brain/fixture/desktop-dark.png)
<!-- slide -->
```ts
// Nested code fence inside a slide (including literal <!-- slide --> comment)
export function hydrateGuestImage(path: string): string {
	return `/api/v1/machines/demo/fs/raw?path=${encodeURIComponent(path)}`;
}
```
````

## Alerts and Admonitions

> [!NOTE]
> Guest images hydrate through `/fs/raw` into bounded `blob:` URLs under `img-src 'self' data: blob: https:`.

> [!TIP]
> Press `ArrowLeft` or `ArrowRight` while focused on any carousel to step through slides.

> [!IMPORTANT]
> Raw HTML attributes and `javascript:` URLs are stripped or escaped before reaching the DOM.

> [!WARNING]
> Files over 50 MB fall back to `repose cp` rather than streaming into browser memory.

> [!CAUTION]
> Sensitive paths under `.ssh`, `.aws`, and `.config/gh` always return `403`.

## Code Block Contrast (`TypeScript`)

```ts
export interface ImageHydrationPolicy {
	maxEntries: number;
	maxBytes: number;
	concurrency: number;
}

export const DEFAULT_POLICY: ImageHydrationPolicy = {
	maxEntries: 40,
	maxBytes: 64 * 1024 * 1024,
	concurrency: 4
};
```

## Architecture Flow

```mermaid
flowchart LR
  MD[Markdown] --> PARSE[Marked + Extensions]
  PARSE --> IMG[Guest Image Hydrator]
  PARSE --> PELE[Pele SVG Renderer]
  IMG --> BLOB[FsBlobCache]
```

## Surface Matrix

| Surface | Context | Local Images | Carousels | Alerts | Code Theme | Notes |
| :--- | :--- | :---: | :---: | :---: | :--- | :--- |
| `FileMarkdownView` | Inspector | Yes | Yes | Yes | Adaptive | Relative to active `.md` file<br>Includes frontmatter & TOC |
| `AgentCanvas` | Chat thread | Yes | Yes | Yes | Adaptive | Relative to thread worktree<br>Streaming-safe tail blocks |
| `AsideCard` | `/btw` popover | Yes | Yes | Yes | Adaptive | Shares unified `.ws-md` rules |

## Verification checklist

- [x] Render `carousel` slides with Prev/Next controls and keyboard navigation
- [x] Hydrate `/home/dev/...`, `./relative.png`, and `file:///...` images into Blob URLs
- [ ] Verify dark and light code block surface separation at `1440x900` and `390x844`

<details>
<summary>Inspect raw command output (`repose-workspace`)</summary>

Long unbroken path check: `/home/dev/.gemini/antigravity-cli/brain/2b0d314e-9e94-486d-9fd3-e11efa8cf203/questionnaire-screenshots.md`.

> Nested blockquote level 1
>
> > Nested blockquote level 2 with `inline_token`

</details>

---

### Standalone Relative Image

![Relative architecture preview](./assets/arch-preview.png)
