import { ref, type ComputedRef } from 'vue';
import type AttachmentUpload from '../AttachmentUpload.vue';
import type { AttachmentFile } from '../AttachmentUpload.vue';

export const CHAT_FILE_DROP_EVENT = 'weknora:chat-file-drop';

export interface UseInputAttachmentsParams {
  isImageUploadEnabledByAgent: ComputedRef<boolean>;
  t: (key: string) => string;
  MessagePlugin: { warning: (msg: string) => void };
}

export function useInputAttachments({
  isImageUploadEnabledByAgent,
  t,
  MessagePlugin,
}: UseInputAttachmentsParams) {
  const uploadedImages = ref<Array<{ file: File; preview: string }>>([]);
  const imageInputRef = ref<HTMLInputElement>();
  const imageUploading = ref(false);

  const attachmentUploadRef = ref<InstanceType<typeof AttachmentUpload>>();
  const uploadedAttachments = ref<AttachmentFile[]>([]);

  const isImageFile = (file: File) => {
    if (file.type.startsWith('image/')) {
      return true;
    }
    const fileName = file.name.toLowerCase();
    return ['.jpg', '.jpeg', '.png', '.gif', '.webp', '.bmp'].some(ext => fileName.endsWith(ext));
  };

  const addImageFiles = (files: File[]) => {
    if (!isImageUploadEnabledByAgent.value) return;
    const allowed = ['image/jpeg', 'image/png', 'image/gif', 'image/webp'];
    const maxSize = 10 * 1024 * 1024;
    for (const file of files) {
      if (uploadedImages.value.length >= 5) {
        MessagePlugin.warning(t('chat.imageTooMany'));
        break;
      }
      if (!allowed.includes(file.type)) {
        MessagePlugin.warning(t('chat.imageTypeSizeError'));
        continue;
      }
      if (file.size > maxSize) {
        MessagePlugin.warning(t('chat.imageTypeSizeError'));
        continue;
      }
      uploadedImages.value.push({ file, preview: URL.createObjectURL(file) });
    }
  };

  const handleDroppedFiles = (files: File[]) => {
    if (!files.length) return;
    const imageFiles = files.filter(isImageFile);
    const attachmentFiles = files.filter(file => !isImageFile(file));

    if (imageFiles.length > 0) {
      if (isImageUploadEnabledByAgent.value) {
        addImageFiles(imageFiles);
      } else {
        MessagePlugin.warning(t('input.imageUploadDisabledByAgent'));
      }
    }

    if (attachmentFiles.length > 0) {
      attachmentUploadRef.value?.addFiles(attachmentFiles);
    }
  };

  const handleChatFileDrop = (event: Event) => {
    const customEvent = event as CustomEvent<{ files?: File[] }>;
    const files = customEvent.detail?.files;
    if (!files || files.length === 0) return;
    handleDroppedFiles(files);
  };

  const handleImageSelect = (event: Event) => {
    const input = event.target as HTMLInputElement;
    if (!input.files) return;
    addImageFiles(Array.from(input.files));
    input.value = '';
  };

  const removeImage = (index: number) => {
    const removed = uploadedImages.value.splice(index, 1);
    if (removed.length > 0) URL.revokeObjectURL(removed[0].preview);
  };

  const triggerImageUpload = () => {
    imageInputRef.value?.click();
  };

  const clearPendingUploads = () => {
    uploadedImages.value.forEach(img => URL.revokeObjectURL(img.preview));
    uploadedImages.value = [];
    attachmentUploadRef.value?.clear();
    uploadedAttachments.value = [];
  };

  const onPaste = (e: ClipboardEvent) => {
    const items = e.clipboardData?.items;
    if (!items) return;
    const imageFiles: File[] = [];
    for (const item of items) {
      if (item.type.startsWith('image/')) {
        const file = item.getAsFile();
        if (file) imageFiles.push(file);
      }
    }
    if (imageFiles.length > 0 && isImageUploadEnabledByAgent.value) {
      e.preventDefault();
      addImageFiles(imageFiles);
    }
  };

  const onDrop = (e: DragEvent) => {
    e.preventDefault();
    const files = e.dataTransfer?.files;
    if (!files || files.length === 0) return;
    handleDroppedFiles(Array.from(files));
  };

  const onDragOver = (e: DragEvent) => {
    e.preventDefault();
  };

  return {
    uploadedImages,
    imageInputRef,
    imageUploading,
    attachmentUploadRef,
    uploadedAttachments,
    handleChatFileDrop,
    handleImageSelect,
    addImageFiles,
    removeImage,
    triggerImageUpload,
    clearPendingUploads,
    onPaste,
    onDrop,
    onDragOver,
  };
}
