package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

type enrollmentTestFixture struct {
	course *model.Course

	studentIDs []string
}

func setupEnrollmentTest(
	t *testing.T,
	pool *pgxpool.Pool,
	teacherUsername string,
	studentUsernames []string,
	capacity *int,
	courseStatus string,
) enrollmentTestFixture {

	t.Helper()

	teacherID := createTestTeacher(
		t,
		pool,
		teacherUsername,
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	studentIDs := make(
		[]string,
		0,
		len(studentUsernames),
	)

	for _, username := range studentUsernames {

		studentID := createTestEnrollmentStudent(
			t,
			pool,
			username,
		)

		studentIDs = append(
			studentIDs,
			studentID,
		)

		t.Cleanup(
			func() {
				cleanupTestEnrollmentStudent(
					t,
					pool,
					studentID,
				)
			},
		)
	}

	courseRepository := NewCourseRepository(
		pool,
	)

	course, err := courseRepository.Create(
		context.Background(),
		teacherID,
		"Enrollment Test Course",
		nil,
		capacity,
	)

	if err != nil {
		t.Fatal(err)
	}

	setTestCourseStatus(
		t,
		pool,
		course.ID,
		courseStatus,
	)

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				course.ID,
			)
		},
	)

	return enrollmentTestFixture{
		course:     course,
		studentIDs: studentIDs,
	}
}

func TestEnrollmentRepository_Enroll_UnlimitedCourse(
	t *testing.T,
) {

	pool := setupTestDB(t)

	fixture := setupEnrollmentTest(
		t,
		pool,
		"enroll_unlimited_teacher",
		[]string{
			"enroll_unlimited_student",
		},
		nil,
		model.CourseStatusPublished,
	)

	repository := NewEnrollmentRepository(
		pool,
	)

	enrollment, err := repository.Enroll(
		context.Background(),
		fixture.course.ID,
		fixture.studentIDs[0],
	)

	if err != nil {
		t.Fatal(err)
	}

	if enrollment.ID == "" {
		t.Fatal(
			"expected database-generated enrollment ID",
		)
	}

	if enrollment.CourseID != fixture.course.ID {
		t.Fatalf(
			"expected course ID %s, got %s",
			fixture.course.ID,
			enrollment.CourseID,
		)
	}

	if enrollment.StudentID != fixture.studentIDs[0] {
		t.Fatalf(
			"expected student ID %s, got %s",
			fixture.studentIDs[0],
			enrollment.StudentID,
		)
	}

	if enrollment.Status != model.EnrollmentStatusActive {
		t.Fatalf(
			"expected active status, got %s",
			enrollment.Status,
		)
	}

	if enrollment.CreatedAt.IsZero() {
		t.Fatal(
			"expected created time",
		)
	}

	if enrollment.UpdatedAt.IsZero() {
		t.Fatal(
			"expected updated time",
		)
	}
}

func TestEnrollmentRepository_Enroll_CourseNotOpen(
	t *testing.T,
) {

	tests := []struct {
		name            string
		status          string
		teacherUsername string
		studentUsername string
	}{
		{
			name:            "draft",
			status:          model.CourseStatusDraft,
			teacherUsername: "enroll_draft_teacher",
			studentUsername: "enroll_draft_student",
		},
		{
			name:            "archived",
			status:          model.CourseStatusArchived,
			teacherUsername: "enroll_archive_teacher",
			studentUsername: "enroll_archive_student",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			pool := setupTestDB(t)

			fixture := setupEnrollmentTest(
				t,
				pool,
				test.teacherUsername,
				[]string{
					test.studentUsername,
				},
				nil,
				test.status,
			)

			repository := NewEnrollmentRepository(
				pool,
			)

			_, err := repository.Enroll(
				context.Background(),
				fixture.course.ID,
				fixture.studentIDs[0],
			)

			if !errors.Is(
				err,
				ErrCourseNotOpenForEnrollment,
			) {
				t.Fatalf(
					"expected ErrCourseNotOpenForEnrollment, got %v",
					err,
				)
			}

			count := countTestActiveEnrollments(
				t,
				pool,
				fixture.course.ID,
			)

			if count != 0 {
				t.Fatalf(
					"expected no enrollments, got %d",
					count,
				)
			}
		})
	}
}

func TestEnrollmentRepository_Enroll_CourseNotFound(
	t *testing.T,
) {

	pool := setupTestDB(t)

	studentID := createTestEnrollmentStudent(
		t,
		pool,
		"enroll_missing_course_student",
	)

	t.Cleanup(
		func() {
			cleanupTestEnrollmentStudent(
				t,
				pool,
				studentID,
			)
		},
	)

	repository := NewEnrollmentRepository(
		pool,
	)

	_, err := repository.Enroll(
		context.Background(),
		"00000000-0000-0000-0000-000000000000",
		studentID,
	)

	if !errors.Is(
		err,
		ErrCourseNotFound,
	) {
		t.Fatalf(
			"expected ErrCourseNotFound, got %v",
			err,
		)
	}
}

func TestEnrollmentRepository_Enroll_StudentNotFound(
	t *testing.T,
) {

	pool := setupTestDB(t)

	fixture := setupEnrollmentTest(
		t,
		pool,
		"enroll_missing_student_teacher",
		nil,
		nil,
		model.CourseStatusPublished,
	)

	repository := NewEnrollmentRepository(
		pool,
	)

	_, err := repository.Enroll(
		context.Background(),
		fixture.course.ID,
		"00000000-0000-0000-0000-000000000000",
	)

	if !errors.Is(
		err,
		ErrUserNotFound,
	) {
		t.Fatalf(
			"expected ErrUserNotFound, got %v",
			err,
		)
	}

	count := countTestActiveEnrollments(
		t,
		pool,
		fixture.course.ID,
	)

	if count != 0 {
		t.Fatalf(
			"expected no enrollments, got %d",
			count,
		)
	}
}

func TestEnrollmentRepository_Enroll_Duplicate(
	t *testing.T,
) {

	pool := setupTestDB(t)

	fixture := setupEnrollmentTest(
		t,
		pool,
		"enroll_duplicate_teacher",
		[]string{
			"enroll_duplicate_student",
		},
		nil,
		model.CourseStatusPublished,
	)

	repository := NewEnrollmentRepository(
		pool,
	)

	_, err := repository.Enroll(
		context.Background(),
		fixture.course.ID,
		fixture.studentIDs[0],
	)

	if err != nil {
		t.Fatal(err)
	}

	_, err = repository.Enroll(
		context.Background(),
		fixture.course.ID,
		fixture.studentIDs[0],
	)

	if !errors.Is(
		err,
		ErrEnrollmentAlreadyExists,
	) {
		t.Fatalf(
			"expected ErrEnrollmentAlreadyExists, got %v",
			err,
		)
	}

	count := countTestActiveEnrollments(
		t,
		pool,
		fixture.course.ID,
	)

	if count != 1 {
		t.Fatalf(
			"expected one enrollment, got %d",
			count,
		)
	}
}

func TestEnrollmentRepository_Enroll_CapacityReached(
	t *testing.T,
) {

	pool := setupTestDB(t)

	capacity := 1

	fixture := setupEnrollmentTest(
		t,
		pool,
		"enroll_full_teacher",
		[]string{
			"enroll_full_student_one",
			"enroll_full_student_two",
		},
		&capacity,
		model.CourseStatusPublished,
	)

	repository := NewEnrollmentRepository(
		pool,
	)

	_, err := repository.Enroll(
		context.Background(),
		fixture.course.ID,
		fixture.studentIDs[0],
	)

	if err != nil {
		t.Fatal(err)
	}

	_, err = repository.Enroll(
		context.Background(),
		fixture.course.ID,
		fixture.studentIDs[1],
	)

	if !errors.Is(
		err,
		ErrCourseCapacityReached,
	) {
		t.Fatalf(
			"expected ErrCourseCapacityReached, got %v",
			err,
		)
	}

	count := countTestActiveEnrollments(
		t,
		pool,
		fixture.course.ID,
	)

	if count != 1 {
		t.Fatalf(
			"expected one active enrollment, got %d",
			count,
		)
	}
}

func TestEnrollmentRepository_Enroll_ConcurrentLastSeat(
	t *testing.T,
) {

	pool := setupTestDB(t)

	capacity := 1

	fixture := setupEnrollmentTest(
		t,
		pool,
		"enroll_concurrent_teacher",
		[]string{
			"enroll_concurrent_student_one",
			"enroll_concurrent_student_two",
		},
		&capacity,
		model.CourseStatusPublished,
	)

	repository := NewEnrollmentRepository(
		pool,
	)

	start := make(
		chan struct{},
	)

	results := make(
		chan error,
		2,
	)

	for _, studentID := range fixture.studentIDs {

		go func(
			currentStudentID string,
		) {

			<-start

			_, err := repository.Enroll(
				context.Background(),
				fixture.course.ID,
				currentStudentID,
			)

			results <- err
		}(
			studentID,
		)
	}

	close(
		start,
	)

	successCount := 0
	capacityErrorCount := 0

	for range 2 {

		err := <-results

		switch {

		case err == nil:
			successCount++

		case errors.Is(
			err,
			ErrCourseCapacityReached,
		):
			capacityErrorCount++

		default:
			t.Fatalf(
				"unexpected concurrent enrollment error: %v",
				err,
			)
		}
	}

	if successCount != 1 {
		t.Fatalf(
			"expected one successful enrollment, got %d",
			successCount,
		)
	}

	if capacityErrorCount != 1 {
		t.Fatalf(
			"expected one capacity error, got %d",
			capacityErrorCount,
		)
	}

	count := countTestActiveEnrollments(
		t,
		pool,
		fixture.course.ID,
	)

	if count != 1 {
		t.Fatalf(
			"expected exactly one stored enrollment, got %d",
			count,
		)
	}
}

func createTestEnrollmentStudent(
	t *testing.T,
	pool *pgxpool.Pool,
	username string,
) string {

	t.Helper()

	var studentID string

	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO users (
			username,
			password_hash,
			role
		)
		VALUES ($1, $2, $3)
		RETURNING id::text
		`,
		username,
		"fake_hash",
		model.UserRoleStudent,
	).Scan(
		&studentID,
	)

	if err != nil {
		t.Fatal(err)
	}

	return studentID
}

func cleanupTestEnrollmentStudent(
	t *testing.T,
	pool *pgxpool.Pool,
	studentID string,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		DELETE FROM users
		WHERE id = $1
		`,
		studentID,
	)

	if err != nil {
		t.Fatal(err)
	}
}

func countTestActiveEnrollments(
	t *testing.T,
	pool *pgxpool.Pool,
	courseID string,
) int {

	t.Helper()

	var count int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM course_enrollments
		WHERE course_id = $1
			AND status = $2
		`,
		courseID,
		model.EnrollmentStatusActive,
	).Scan(
		&count,
	)

	if err != nil {
		t.Fatal(err)
	}

	return count
}

func TestEnrollmentRepository_HasActiveEnrollment(
	t *testing.T,
) {

	pool := setupTestDB(t)

	fixture := setupEnrollmentTest(
		t,
		pool,
		"enrollment_exists_teacher",
		[]string{
			"enrollment_exists_student",
			"enrollment_exists_other_student",
		},
		nil,
		model.CourseStatusPublished,
	)

	enrollmentRepository :=
		NewEnrollmentRepository(
			pool,
		)

	enrollment, err := enrollmentRepository.Enroll(
		context.Background(),
		fixture.course.ID,
		fixture.studentIDs[0],
	)

	if err != nil {
		t.Fatal(err)
	}

	courseRepository := NewCourseRepository(
		pool,
	)

	otherCourse, err := courseRepository.Create(
		context.Background(),
		fixture.course.TeacherID,
		"Other Enrollment Course",
		nil,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				otherCourse.ID,
			)
		},
	)

	tests := []struct {
		name      string
		courseID  string
		studentID string
		expected  bool
	}{
		{
			name:      "active_enrollment",
			courseID:  fixture.course.ID,
			studentID: fixture.studentIDs[0],
			expected:  true,
		},
		{
			name:      "other_student",
			courseID:  fixture.course.ID,
			studentID: fixture.studentIDs[1],
			expected:  false,
		},
		{
			name:      "other_course",
			courseID:  otherCourse.ID,
			studentID: fixture.studentIDs[0],
			expected:  false,
		},
		{
			name: "course_not_found",
			courseID: "00000000-0000-0000-" +
				"0000-000000000000",
			studentID: fixture.studentIDs[0],
			expected:  false,
		},
		{
			name:     "student_not_found",
			courseID: fixture.course.ID,
			studentID: "00000000-0000-0000-" +
				"0000-000000000000",
			expected: false,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			exists, err :=
				enrollmentRepository.
					HasActiveEnrollment(
						context.Background(),
						test.courseID,
						test.studentID,
					)

			if err != nil {
				t.Fatal(err)
			}

			if exists != test.expected {
				t.Fatalf(
					"expected enrollment existence %t, got %t",
					test.expected,
					exists,
				)
			}
		})
	}

	setTestEnrollmentStatus(
		t,
		pool,
		enrollment.ID,
		model.EnrollmentStatusWithdrawn,
	)

	exists, err :=
		enrollmentRepository.HasActiveEnrollment(
			context.Background(),
			fixture.course.ID,
			fixture.studentIDs[0],
		)

	if err != nil {
		t.Fatal(err)
	}

	if exists {
		t.Fatal(
			"withdrawn enrollment must not be active",
		)
	}
}

func TestEnrollmentRepository_ListByStudent(
	t *testing.T,
) {

	pool := setupTestDB(t)

	teacherID := createTestTeacher(
		t,
		pool,
		"enroll_list_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	studentID := createTestEnrollmentStudent(
		t,
		pool,
		"enroll_list_student",
	)

	t.Cleanup(
		func() {
			cleanupTestEnrollmentStudent(
				t,
				pool,
				studentID,
			)
		},
	)

	otherStudentID := createTestEnrollmentStudent(
		t,
		pool,
		"enroll_list_other_student",
	)

	t.Cleanup(
		func() {
			cleanupTestEnrollmentStudent(
				t,
				pool,
				otherStudentID,
			)
		},
	)

	courseRepository := NewCourseRepository(
		pool,
	)

	enrollmentRepository := NewEnrollmentRepository(
		pool,
	)

	olderCourse, olderEnrollment :=
		createTestEnrolledCourseForList(
			t,
			pool,
			courseRepository,
			enrollmentRepository,
			teacherID,
			studentID,
			"Older Enrolled Course",
			nil,
			nil,
		)

	description := "带描述的已选课程"
	capacity := 50

	middleCourse, middleEnrollment :=
		createTestEnrolledCourseForList(
			t,
			pool,
			courseRepository,
			enrollmentRepository,
			teacherID,
			studentID,
			"Middle Enrolled Course",
			&description,
			&capacity,
		)

	newestCourse, newestEnrollment :=
		createTestEnrolledCourseForList(
			t,
			pool,
			courseRepository,
			enrollmentRepository,
			teacherID,
			studentID,
			"Newest Enrolled Course",
			nil,
			nil,
		)

	archivedCourse, _ :=
		createTestEnrolledCourseForList(
			t,
			pool,
			courseRepository,
			enrollmentRepository,
			teacherID,
			studentID,
			"Archived Enrolled Course",
			nil,
			nil,
		)

	setTestCourseStatus(
		t,
		pool,
		archivedCourse.ID,
		model.CourseStatusArchived,
	)

	_, withdrawnEnrollment :=
		createTestEnrolledCourseForList(
			t,
			pool,
			courseRepository,
			enrollmentRepository,
			teacherID,
			studentID,
			"Withdrawn Course",
			nil,
			nil,
		)

	setTestEnrollmentStatus(
		t,
		pool,
		withdrawnEnrollment.ID,
		model.EnrollmentStatusWithdrawn,
	)

	createTestEnrolledCourseForList(
		t,
		pool,
		courseRepository,
		enrollmentRepository,
		teacherID,
		otherStudentID,
		"Other Student Course",
		nil,
		nil,
	)

	setTestEnrollmentCreatedAt(
		t,
		pool,
		olderEnrollment.ID,
		time.Date(
			2026,
			time.August,
			1,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	setTestEnrollmentCreatedAt(
		t,
		pool,
		middleEnrollment.ID,
		time.Date(
			2026,
			time.August,
			2,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	setTestEnrollmentCreatedAt(
		t,
		pool,
		newestEnrollment.ID,
		time.Date(
			2026,
			time.August,
			3,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	firstPage, err := enrollmentRepository.ListByStudent(
		context.Background(),
		studentID,
		2,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(firstPage) != 2 {
		t.Fatalf(
			"expected 2 enrolled courses, got %d",
			len(firstPage),
		)
	}

	if firstPage[0].Course.ID != newestCourse.ID {
		t.Fatalf(
			"expected newest course first, got %s",
			firstPage[0].Course.Title,
		)
	}

	if firstPage[1].Course.ID != middleCourse.ID {
		t.Fatalf(
			"expected middle course second, got %s",
			firstPage[1].Course.Title,
		)
	}

	if firstPage[1].Course.Description == nil ||
		*firstPage[1].Course.Description != description {

		t.Fatal(
			"unexpected course description",
		)
	}

	if firstPage[1].Course.Capacity == nil ||
		*firstPage[1].Course.Capacity != capacity {

		t.Fatal(
			"unexpected course capacity",
		)
	}

	secondPage, err := enrollmentRepository.ListByStudent(
		context.Background(),
		studentID,
		2,
		2,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(secondPage) != 1 {
		t.Fatalf(
			"expected 1 enrolled course, got %d",
			len(secondPage),
		)
	}

	if secondPage[0].Course.ID != olderCourse.ID {
		t.Fatalf(
			"expected older course on second page, got %s",
			secondPage[0].Course.Title,
		)
	}

	allCourses := append(
		firstPage,
		secondPage...,
	)

	for _, enrolledCourse := range allCourses {

		if enrolledCourse.Enrollment.StudentID != studentID {
			t.Fatalf(
				"unexpected student ID %s",
				enrolledCourse.Enrollment.StudentID,
			)
		}

		if enrolledCourse.Enrollment.Status !=
			model.EnrollmentStatusActive {

			t.Fatalf(
				"unexpected enrollment status %s",
				enrolledCourse.Enrollment.Status,
			)
		}

		if enrolledCourse.Course.Status !=
			model.CourseStatusPublished {

			t.Fatalf(
				"unexpected course status %s",
				enrolledCourse.Course.Status,
			)
		}

		if enrolledCourse.Enrollment.CourseID !=
			enrolledCourse.Course.ID {

			t.Fatal(
				"enrollment course ID does not match course",
			)
		}
	}
}

func TestEnrollmentRepository_ListByStudent_Empty(
	t *testing.T,
) {

	pool := setupTestDB(t)

	studentID := createTestEnrollmentStudent(
		t,
		pool,
		"enroll_empty_list_student",
	)

	t.Cleanup(
		func() {
			cleanupTestEnrollmentStudent(
				t,
				pool,
				studentID,
			)
		},
	)

	enrollmentRepository := NewEnrollmentRepository(
		pool,
	)

	enrolledCourses, err :=
		enrollmentRepository.ListByStudent(
			context.Background(),
			studentID,
			20,
			0,
		)

	if err != nil {
		t.Fatal(err)
	}

	if enrolledCourses == nil {
		t.Fatal(
			"expected empty non-nil enrolled course slice",
		)
	}

	if len(enrolledCourses) != 0 {
		t.Fatalf(
			"expected no enrolled courses, got %d",
			len(enrolledCourses),
		)
	}
}

func createTestEnrolledCourseForList(
	t *testing.T,
	pool *pgxpool.Pool,
	courseRepository *CourseRepository,
	enrollmentRepository *EnrollmentRepository,
	teacherID string,
	studentID string,
	title string,
	description *string,
	capacity *int,
) (*model.Course, *model.CourseEnrollment) {

	t.Helper()

	course, err := courseRepository.Create(
		context.Background(),
		teacherID,
		title,
		description,
		capacity,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				course.ID,
			)
		},
	)

	setTestCourseStatus(
		t,
		pool,
		course.ID,
		model.CourseStatusPublished,
	)

	enrollment, err := enrollmentRepository.Enroll(
		context.Background(),
		course.ID,
		studentID,
	)

	if err != nil {
		t.Fatal(err)
	}

	return course, enrollment
}

func setTestEnrollmentCreatedAt(
	t *testing.T,
	pool *pgxpool.Pool,
	enrollmentID string,
	createdAt time.Time,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE course_enrollments
		SET created_at = $2
		WHERE id = $1
		`,
		enrollmentID,
		createdAt,
	)

	if err != nil {
		t.Fatal(err)
	}
}

func setTestEnrollmentStatus(
	t *testing.T,
	pool *pgxpool.Pool,
	enrollmentID string,
	status string,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE course_enrollments
		SET
			status = $2,
			updated_at = NOW()
		WHERE id = $1
		`,
		enrollmentID,
		status,
	)

	if err != nil {
		t.Fatal(err)
	}
}
