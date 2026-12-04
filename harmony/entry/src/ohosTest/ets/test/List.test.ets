import performanceAndLeaksTests from './PerformanceAndLeaks.test';
import wave30FlagshipE2ETests from './Wave30FlagshipE2E.test';
import nativeScreenVideoTests from './NativeScreenVideo.test';

export default function testsuite(): void {
  performanceAndLeaksTests();
  wave30FlagshipE2ETests();
  nativeScreenVideoTests();
}
