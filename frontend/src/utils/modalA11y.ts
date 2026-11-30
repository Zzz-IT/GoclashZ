import { onBeforeUnmount, watch, type Ref } from 'vue';

const FOCUSABLE =
  'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

/**
 * 手写弹窗的可访问性补丁。
 *
 * 项目里的弹窗都是裸 div：没有 ESC 关闭、没有焦点管理，读屏软件也不会当成对话框。
 * 这里补上三件事——
 *   1) ESC 关闭（只在弹窗打开时监听，捕获阶段拦下，避免被页面其它快捷键抢走）；
 *   2) Tab 焦点在卡片内循环，不会跑到背景页面；
 *   3) 关闭后把焦点还给打开它的那个元素。
 *
 * @param isOpen  弹窗是否打开（组件自己的 v-if/v-show 标记）
 * @param close   关闭动作（组件自己的关闭函数）
 * @param cardRef 卡片根元素，需带 tabindex="-1"
 */
export function useModalA11y(isOpen: Ref<boolean>, close: () => void, cardRef: Ref<HTMLElement | null>) {
  let lastFocused: HTMLElement | null = null;
  let listening = false;

  const onKeydown = (event: KeyboardEvent) => {
    if (event.key === 'Escape') {
      event.preventDefault();
      event.stopPropagation();
      close();
      return;
    }
    if (event.key !== 'Tab') return;

    const root = cardRef.value;
    if (!root) return;
    const focusables = Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE)).filter(
      (el) => el.offsetParent !== null || el === root
    );
    if (focusables.length === 0) {
      event.preventDefault();
      root.focus();
      return;
    }

    const first = focusables[0];
    const last = focusables[focusables.length - 1];
    const active = document.activeElement as HTMLElement | null;

    if (!event.shiftKey && active === last) {
      event.preventDefault();
      first.focus();
    } else if (event.shiftKey && (active === first || active === root)) {
      event.preventDefault();
      last.focus();
    }
  };

  const start = () => {
    if (listening) return;
    listening = true;
    lastFocused = document.activeElement as HTMLElement | null;
    window.addEventListener('keydown', onKeydown, true);
    // 等 DOM 真正渲染出来再收焦点，否则 ref 还是 null。
    requestAnimationFrame(() => cardRef.value?.focus());
  };

  const stop = () => {
    if (!listening) return;
    listening = false;
    window.removeEventListener('keydown', onKeydown, true);
    lastFocused?.focus?.();
    lastFocused = null;
  };

  watch(isOpen, (open) => (open ? start() : stop()), { immediate: true });
  onBeforeUnmount(stop);
}
