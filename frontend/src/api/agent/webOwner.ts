import { computed, ref } from 'vue';
import { channelLabels } from '../../i18n/locales/channelLabels';

interface WebOwnerApi {
  get: (id: string) => Promise<{ bound: boolean }>;
  bind: (id: string) => Promise<unknown>;
  unbind: (id: string) => Promise<unknown>;
}

type OwnerError = 'ownerLoadFailed' | 'ownerUnchanged' | 'ownerUnknown';

export function useWebOwnerBinding(
  api: WebOwnerApi,
  translate: (key: OwnerError) => string = key => channelLabels['zh-CN'][key],
) {
  const bound = ref<boolean | null>(null);
  const loading = ref(false);
  const errorKey = ref<OwnerError | ''>('');
  const error = computed(() => errorKey.value ? translate(errorKey.value) : '');
  let version = 0;

  function reset() {
    version++;
    bound.value = null;
    loading.value = false;
    errorKey.value = '';
  }

  async function read(id: string) {
    const result = await api.get(id);
    if (typeof result?.bound !== 'boolean') throw new Error('Invalid binding status');
    return result.bound;
  }

  async function load(id: string) {
    const request = ++version;
    bound.value = null;
    errorKey.value = '';
    loading.value = true;
    try {
      const value = await read(id);
      if (request === version) bound.value = value;
    } catch {
      if (request === version) errorKey.value = 'ownerLoadFailed';
    } finally {
      if (request === version) loading.value = false;
    }
  }

  async function change(id: string, desired: boolean) {
    if (loading.value || bound.value === null || bound.value === desired) return false;
    const request = ++version;
    loading.value = true;
    errorKey.value = '';
    try {
      await (desired ? api.bind(id) : api.unbind(id));
      const value = await read(id);
      if (request !== version) return false;
      bound.value = value;
      if (value !== desired) {
        errorKey.value = 'ownerUnchanged';
        return false;
      }
      return true;
    } catch {
      if (request === version) {
        bound.value = null;
        errorKey.value = 'ownerUnknown';
      }
      return false;
    } finally {
      if (request === version) loading.value = false;
    }
  }

  return { bound, loading, error, reset, load, change };
}
