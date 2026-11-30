import { X } from 'lucide-react';
import { useCallback, useState, type ClipboardEvent } from 'react';

import {
  fileToPendingImage,
  imageDataUrl,
  isAllowedImageType,
  MAX_IMAGE_BYTES,
  type AllowedImageType,
  type PendingImage
} from './imageLimits';

/** Anthropic's Messages API accepts at most this many images in one request. */
export const MAX_IMAGES = 20;

export const IMAGE_TYPES_HELP = 'Images must be PNG, JPEG, WebP or GIF, up to 5MB.';

/** The image files a paste carries: a screenshot copied to the clipboard is one. */
export function pastedImageFiles(event: ClipboardEvent): File[] {
  return Array.from(event.clipboardData.items)
    .filter((item) => item.kind === 'file' && item.type.startsWith('image/'))
    .map((item) => item.getAsFile())
    .filter((file): file is File => file !== null);
}

/**
 * The images waiting in a composer: read into memory as base64 when pasted or dropped, shown as
 * thumbnails until sent, refused inline when the type or size is not one the backend takes. With
 * `enabled` false the box takes no images and every call does nothing.
 */
export function useImageAttachments(enabled: boolean) {
  const [images, setImages] = useState<PendingImage[]>([]);
  const [error, setError] = useState<string | null>(null);

  /** Reads accepted image files into memory and adds them as pending attachments. */
  const add = useCallback(
    async (files: File[]) => {
      if (!enabled || files.length === 0) return;
      const valid = files.filter(
        (file) => isAllowedImageType(file.type) && file.size > 0 && file.size <= MAX_IMAGE_BYTES
      );
      const room = Math.max(0, MAX_IMAGES - images.length);
      const accepted = valid.slice(0, room);
      if (valid.length < files.length) setError(IMAGE_TYPES_HELP);
      else if (accepted.length < valid.length) setError(`Up to ${MAX_IMAGES} images per message.`);
      else setError(null);
      if (accepted.length === 0) return;
      try {
        const read = await Promise.all(
          accepted.map((file) => fileToPendingImage(file, file.type as AllowedImageType))
        );
        setImages((current) => [...current, ...read].slice(0, MAX_IMAGES));
      } catch {
        setError('Could not read the image.');
      }
    },
    [enabled, images.length]
  );

  const remove = useCallback((index: number) => {
    setImages((current) => current.filter((_, i) => i !== index));
  }, []);

  /** Empties the strip once its images are on their way. */
  const clear = useCallback(() => {
    setImages([]);
    setError(null);
  }, []);

  /** Puts images back after a refused send, unless the owner has attached others since. */
  const restore = useCallback((sent: PendingImage[]) => {
    setImages((current) => (current.length > 0 ? current : sent));
  }, []);

  /**
   * Takes an image paste for the strip. Only an image paste is intercepted; a plain text paste still
   * inserts normally.
   */
  const paste = useCallback(
    (event: ClipboardEvent) => {
      if (!enabled) return;
      const files = pastedImageFiles(event);
      if (files.length === 0) return;
      event.preventDefault();
      void add(files);
    },
    [enabled, add]
  );

  return { images, error, add, remove, clear, restore, paste };
}

/** The pending images as small thumbnails, each with a remove control. */
export function ImageThumbnails({
  images,
  onRemove,
  className
}: {
  images: PendingImage[];
  onRemove: (index: number) => void;
  className?: string;
}) {
  if (images.length === 0) return null;
  return (
    <div className={className} data-testid="composer-images">
      {images.map((image, index) => (
        <div key={index} className="relative">
          <img
            src={imageDataUrl(image)}
            alt=""
            className="border-border size-14 border object-cover"
            data-testid="composer-image-thumbnail"
          />
          <button
            type="button"
            onClick={() => onRemove(index)}
            aria-label="Remove image"
            data-testid="composer-image-remove"
            className="bg-background border-border text-foreground absolute -top-2 -right-2 flex size-5 items-center justify-center border"
          >
            <X className="size-3" aria-hidden="true" />
          </button>
        </div>
      ))}
    </div>
  );
}
