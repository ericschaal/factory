function statusText(upload) {
  if (upload.paused) return "Upload paused. Click Resume to continue."
  return "Uploading"
}

function uploadControls(upload) {
  if (!upload.paused) return [button("Pause", upload.pause)]
  if (upload.sessionExpired) return [button("Reconnect", upload.reconnectAndResume)]
  return [button("Resume", upload.resume)]
}
