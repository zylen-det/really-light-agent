let lastTimestamp = 0;

/** Creates a browser-local ID using only a monotonic timestamp. */
export const createClientId = () => {
  const timestamp = Math.max(Date.now(), lastTimestamp + 1);
  lastTimestamp = timestamp;
  return `client-${timestamp.toString(36)}`;
};
