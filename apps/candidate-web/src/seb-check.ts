export interface CameraCheckResult {
  ok: boolean;
  reason: 'granted' | 'denied' | 'no_device' | 'insecure_context' | 'unsupported' | 'error';
}

/**
 * Early SEB check: asks for camera permission over a trusted HTTPS origin.
 * The stream is stopped immediately; no frames are captured, rendered or saved.
 */
export async function checkCameraPermission(
  media: MediaDevicesLike,
  isSecureContext = true,
): Promise<CameraCheckResult> {
  if (!isSecureContext) return { ok: false, reason: 'insecure_context' };
  if (!media || typeof media.getUserMedia !== 'function') return { ok: false, reason: 'unsupported' };
  let stream: MediaStreamLike;
  try {
    stream = await media.getUserMedia({ video: true, audio: false });
  } catch (err) {
    const name = (err as { name?: string })?.name ?? '';
    if (name === 'NotAllowedError' || name === 'PermissionDeniedError') return { ok: false, reason: 'denied' };
    if (name === 'NotFoundError' || name === 'DevicesNotFoundError') return { ok: false, reason: 'no_device' };
    return { ok: false, reason: 'error' };
  }
  for (const track of stream.getTracks()) track.stop();
  return { ok: true, reason: 'granted' };
}

export interface MediaStreamLike {
  getTracks(): Array<{ stop(): void }>;
}

export interface MediaDevicesLike {
  getUserMedia(constraints: { video: boolean; audio: boolean }): Promise<MediaStreamLike>;
}
