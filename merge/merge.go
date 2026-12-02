package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// -------------------- Логирование --------------------
var logFile *os.File
var logMu sync.Mutex

func setupLog(dir string) {
	f, err := os.OpenFile(filepath.Join(dir, "out.log"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return
	}
	logFile = f
}

func lprint(s string) {
	fmt.Print(s)
	logMu.Lock()
	if logFile != nil {
		logFile.WriteString(s)
	}
	logMu.Unlock()
}

func lprintf(format string, a ...any) {
	s := fmt.Sprintf(format, a...)
	lprint(s)
}

// -------------------- Вспомогательные утилиты --------------------
func naturalLess(a, b string) bool {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		ca, cb := a[i], b[j]
		aDigit := isDigit(ca)
		bDigit := isDigit(cb)
		if aDigit && bDigit {
			numA, endA := extractNumber(a, i)
			numB, endB := extractNumber(b, j)
			if numA != numB {
				return numA < numB
			}
			i, j = endA, endB
			continue
		}
		if aDigit != bDigit {
			return aDigit
		}
		if ca != cb {
			return ca < cb
		}
		i++
		j++
	}
	return len(a) < len(b)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func extractNumber(s string, start int) (int, int) {
	end := start
	for end < len(s) && isDigit(s[end]) {
		end++
	}
	n, _ := strconv.Atoi(s[start:end])
	return n, end
}

func createProgressBar(percent int, width int) string {
	if percent > 100 {
		percent = 100
	}
	filled := int(float64(percent) / 100.0 * float64(width))
	if filled > width {
		filled = width
	}
	bar := strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
	return fmt.Sprintf("[%s] %3d%%", bar, percent)
}

// -------------------- Извлечение номера эпизода --------------------
func parseEpisodeNumber(filename string) int {
	base := strings.TrimSuffix(filename, filepath.Ext(filename))
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bep(?:isode)?[\s_.\-]*(\d+)`),
		regexp.MustCompile(`(?i)\bS\d+E(\d+)`),
		regexp.MustCompile(`(?i)\bсерия[\s_.\-]*(\d+)`),
		regexp.MustCompile(`[-–]\s*(\d+)\s*\[`),
		regexp.MustCompile(`\b(\d{2})\b`),
	}
	for _, re := range patterns {
		match := re.FindStringSubmatch(base)
		if len(match) > 1 {
			num, _ := strconv.Atoi(match[1])
			if num > 0 && num < 100 {
				return num
			}
		}
	}
	return 0
}

// -------------------- Получение длительности видео --------------------
func getDuration(filePath string) float64 {
	cmd := exec.Command("ffprobe", "-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1", filePath)
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	dur, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0
	}
	return dur
}

// -------------------- Структуры данных --------------------
type VideoInfo struct {
	FileName string
	Episode  int
}
type AudioInfo struct {
	FileName string
	Episode  int
}

type Task struct {
	VideoFile   string
	AudioFile   string
	DisplayName string // для отображения в прогрессе
	Episode     int    // не обязателен, но полезен
	OutputExt   string // расширение выходного файла (берётся из видео)
}

// -------------------- Функции для работы с директорией --------------------
func getWorkingDirectory() string {
	if len(os.Args) > 1 {
		return os.Args[1]
	}
	exePath, err := os.Executable()
	if err != nil {
		lprintf("Ошибка получения пути к exe: %v\n", err)
		os.Exit(1)
	}
	return filepath.Dir(exePath)
}

func ensureOutputDir(dir string) string {
	outputDir := filepath.Join(dir, "output")
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		lprintf("Ошибка при создании директории %s: %v\n", outputDir, err)
		os.Exit(1)
	}
	return outputDir
}

// -------------------- Сканирование файлов --------------------
func scanFiles(dir string) (videos []VideoInfo, audios []AudioInfo) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		lprintf("Ошибка чтения директории: %v\n", err)
		os.Exit(1)
	}

	videoExts := map[string]bool{
		".mkv": true, ".mp4": true, ".avi": true, ".mov": true,
		".webm": true, ".m4v": true, ".wmv": true, ".flv": true,
	}
	audioExts := map[string]bool{
		".mka": true, ".m4a": true, ".aac": true, ".ac3": true,
		".eac3": true, ".dts": true, ".wav": true, ".mp3": true,
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := strings.ToLower(filepath.Ext(name))
		ep := parseEpisodeNumber(name)
		if ep == 0 {
			continue // если номер не найден, пропускаем (можно изменить)
		}
		if videoExts[ext] {
			videos = append(videos, VideoInfo{FileName: name, Episode: ep})
		}
		if audioExts[ext] {
			audios = append(audios, AudioInfo{FileName: name, Episode: ep})
		}
	}
	return
}

// -------------------- Поиск пар по номеру эпизода --------------------
func matchPairs(videos []VideoInfo, audios []AudioInfo) []Task {
	// Карта аудио по эпизоду (если несколько, берём первое)
	audioByEp := make(map[int]string)
	for _, a := range audios {
		if _, exists := audioByEp[a.Episode]; !exists {
			audioByEp[a.Episode] = a.FileName
		}
	}

	var tasks []Task
	for _, v := range videos {
		if audioFile, ok := audioByEp[v.Episode]; ok {
			displayName := strings.TrimSuffix(v.FileName, filepath.Ext(v.FileName))
			ext := filepath.Ext(v.FileName) // расширение видео
			tasks = append(tasks, Task{
				VideoFile:   v.FileName,
				AudioFile:   audioFile,
				DisplayName: displayName,
				Episode:     v.Episode,
				OutputExt:   ext,
			})
		}
	}
	// Сортируем по номеру эпизода (или по DisplayName)
	sort.Slice(tasks, func(i, j int) bool {
		return tasks[i].Episode < tasks[j].Episode
	})
	return tasks
}

// -------------------- Обработка одной задачи (ffmpeg) --------------------
func processTask(task Task, dir, outputDir string, workerID int, statuses []WorkerStatus, printMu *sync.Mutex, progRe *regexp.Regexp) error {
	videoPath := filepath.Join(dir, task.VideoFile)
	audioPath := filepath.Join(dir, task.AudioFile)
	outputFile := filepath.Join(outputDir, fmt.Sprintf("%s%s", task.DisplayName, task.OutputExt))

	totalDur := getDuration(videoPath)

	// Обновляем статус
	printMu.Lock()
	statuses[workerID] = WorkerStatus{
		CurrentFile: task.DisplayName,
		Percent:     0,
		Active:      true,
	}
	printMu.Unlock()

	cmd := exec.Command("ffmpeg",
		"-y", "-i", videoPath, "-i", audioPath,
		"-c", "copy",
		"-map", "0:v", "-map", "0:s?", "-map", "1:a",
		"-map_metadata", "0",
		"-progress", "pipe:1", "-nostats",
		outputFile,
	)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		printMu.Lock()
		statuses[workerID].Active = false
		printMu.Unlock()
		return fmt.Errorf("не удалось получить stdout pipe: %w", err)
	}
	var stderrOut bytes.Buffer
	cmd.Stderr = &stderrOut

	if err := cmd.Start(); err != nil {
		printMu.Lock()
		statuses[workerID].Active = false
		printMu.Unlock()
		return fmt.Errorf("запуск ffmpeg: %w", err)
	}

	// Читаем прогресс
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			if matches := progRe.FindStringSubmatch(line); len(matches) > 1 && totalDur > 0 {
				timeMs, _ := strconv.ParseInt(matches[1], 10, 64)
				pct := int(float64(timeMs) / 1e6 / totalDur * 100)
				if pct > 99 {
					pct = 99
				}
				printMu.Lock()
				if pct > statuses[workerID].Percent {
					statuses[workerID].Percent = pct
				}
				printMu.Unlock()
			}
		}
	}()

	err = cmd.Wait()
	// После завершения выводим stderr, если есть
	if stderrOut.Len() > 0 {
		// Логируем stderr в лог-файл и консоль
		lprintf("  [ffmpeg stderr] %s\n", strings.TrimSpace(stderrOut.String()))
	}

	if err != nil {
		printMu.Lock()
		statuses[workerID].Active = false
		printMu.Unlock()
		return fmt.Errorf("ffmpeg завершился с ошибкой: %w", err)
	}

	// Успех
	printMu.Lock()
	statuses[workerID] = WorkerStatus{
		CurrentFile: task.DisplayName,
		Percent:     100,
		Active:      false,
	}
	printMu.Unlock()
	return nil
}

// -------------------- Запуск воркеров --------------------
type WorkerStatus struct {
	CurrentFile string
	Percent     int
	Active      bool
}

func startWorkers(tasks []Task, dir, outputDir string, workersCount int) int {
	taskChan := make(chan Task, len(tasks))
	for _, t := range tasks {
		taskChan <- t
	}
	close(taskChan)

	statuses := make([]WorkerStatus, workersCount)
	totalFiles := len(tasks)
	var wg sync.WaitGroup
	var printMu sync.Mutex
	var mergedCount int

	// Прогресс-бар (горутина)
	stopProgress := make(chan struct{})
	go func() {
		ticker := time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				printMu.Lock()
				fmt.Print("\r")
				completed := 0
				for _, st := range statuses {
					if !st.Active && st.Percent >= 100 {
						completed++
					}
				}
				s := fmt.Sprintf("%d/%d | ", completed, totalFiles)
				for i, st := range statuses {
					if i > 0 {
						s += " | "
					}
					if st.Active {
						bar := createProgressBar(st.Percent, 25)
						s += fmt.Sprintf("W%d: %s %s", i+1, bar, st.CurrentFile)
					} else {
						s += fmt.Sprintf("W%d: idle", i+1)
					}
				}
				fmt.Print(s + "\r")
				printMu.Unlock()
			case <-stopProgress:
				return
			}
		}
	}()

	progRe := regexp.MustCompile(`out_time_ms=(\d+)`)

	for w := 0; w < workersCount; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for task := range taskChan {
				err := processTask(task, dir, outputDir, workerID, statuses, &printMu, progRe)
				if err != nil {
					// Логируем ошибку через lprintf (попадает и в консоль, и в лог)
					lprintf("\n❌ Ошибка при обработке %s: %v\n", task.DisplayName, err)
				} else {
					lprintf("\n✅ Завершено: %s\n", task.DisplayName)
					printMu.Lock()
					mergedCount++
					printMu.Unlock()
				}
			}
		}(w)
	}

	wg.Wait()
	close(stopProgress)
	return mergedCount
}

// -------------------- main --------------------
func main() {
	dir := getWorkingDirectory()
	setupLog(dir)
	if logFile != nil {
		defer logFile.Close()
	}
	lprintf("Рабочая директория: %s\n\n", dir)

	outputDir := ensureOutputDir(dir)

	videos, audios := scanFiles(dir)
	if len(videos) == 0 {
		lprint("Видеофайлы не найдены.\n")
		return
	}
	if len(audios) == 0 {
		lprint("Аудиофайлы не найдены.\n")
		return
	}

	tasks := matchPairs(videos, audios)
	if len(tasks) == 0 {
		lprint("Не найдено пар файлов для объединения (по номеру эпизода).\n")
		return
	}

	lprintf("Найдено %d пар для объединения. Запускаем обработку...\n\n", len(tasks))

	workersCount := 2
	merged := startWorkers(tasks, dir, outputDir, workersCount)

	fmt.Printf("\n✅ Всего объединено файлов: %d из %d\n", merged, len(tasks))
}
