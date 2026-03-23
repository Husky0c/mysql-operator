/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	mysqlv1 "cn.husky0c/mysql-operator/api/v1"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// MySQLClusterReconciler reconciles a MySQLCluster object
type MySQLClusterReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=mysql.cn.husky0c,resources=mysqlclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=mysql.cn.husky0c,resources=mysqlclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=mysql.cn.husky0c,resources=mysqlclusters/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// TODO(user): Modify the Reconcile function to compare the state specified by
// the MySQLCluster object against the actual cluster state, and then
// perform operations to make the cluster state reflect the state specified by
// the user.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.1/pkg/reconcile
func (r *MySQLClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := logf.FromContext(ctx)
	logger.Info("Start Reconcile MysqlCluster", "namespace", req.Namespace, "name", req.Name)

	var mysqlCluster mysqlv1.MySQLCluster
	if err := r.Get(ctx, req.NamespacedName, &mysqlCluster); err != nil {
		// client.IgnoreNotFound ：如果资源是被删除了才触发的 reconcile，
		// 直接忽略这个错误，不再重试，因为 K8s 的垃圾回收(GC)通常会清理子资源。
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	logger.Info("成功获取到 MySQLCluster 对象", "replicas", mysqlCluster.Spec.Replicas)

	// 1. 定义期望的StatefulSet名称，通常和CR同名
	stsName := mysqlCluster.Name
	namespace := mysqlCluster.Namespace
	// 同时也定义期望的Service名称
	svcName := mysqlCluster.Name

	// 2. 尝试从集群中获取StatefulSet
	var sts appsv1.StatefulSet //StatefulSet是k8s官方在appsv1定义的，区别于项目自定义的mysqlv1
	err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: stsName}, &sts)

	if err != nil && apierrors.IsNotFound(err) {
		// 3. 没有找到对应的StatefulSet资源， 说明还没创建，需要创建该资源
		logger.Info("没有找到对应的StatefulSet 资源, 需要创建", "StatefulSet.Namespace", namespace, "StatefulSet.Name", stsName)
		// 创建StatefulSet 资源
		newSts, buildErr := r.buildStatefulSet(&mysqlCluster)
		if buildErr != nil {
			logger.Error(buildErr, "构建StatefulSet 对象失败")
			return ctrl.Result{}, buildErr
		}

		// 调用kube-apiserver 实际创建
		if createErr := r.Create(ctx, newSts); createErr != nil {
			logger.Error(createErr, "创建StatefulSet 失败")
			return ctrl.Result{}, createErr
		}

		// 创建成功，写入日志
		logger.Info("创建StatefulSet 成功！", "Name", newSts.Name)
		return ctrl.Result{}, nil
	} else if err != nil {
		// 获取StatefulSet时出现了其他未知情况（比如网络问题、权限问题）
		logger.Error(err, "获取StatefulSet 失败")
		return ctrl.Result{}, err
	}

	// 同时尝试获取集群中的SVC
	var svc corev1.Service
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: svcName}, &svc); err != nil && apierrors.IsNotFound(err) {
		// 没有找到svc资源，准备创建该资源
		logger.Info("没有找到对应的Service 资源，需要创建", "Service.Namespace", namespace, "Service.Name", svcName)
		newSvc, builderr := r.buildHeadlessService(&mysqlCluster)
		if builderr != nil {
			logger.Error(err, "构建Service 资源失败")
			return ctrl.Result{}, builderr
		}

		if createErr := r.Create(ctx, newSvc); createErr != nil {
			logger.Error(createErr, "创建Service 资源失败")
			return ctrl.Result{}, createErr
		}

		// 创建成功，写入日志
		logger.Info("创建Service 资源成功", "Name", svc.Name)
		return ctrl.Result{}, nil
	} else if err != nil {
		logger.Error(err, "获取Service 失败")
		return ctrl.Result{}, err
	}

	// 5. 此时StatefulSet 已存在
	// 后续需要根据实际状态与期望状态之间的差异执行Update
	logger.Info("StatefulSet 已存在，执行状态同步", "StatefulSet.Name", stsName)
	logger.Info("Service 资源已存在，执行状态同步", "Service.Name", svcName)

	// 更新标志位
	needUpdate := false

	// 副本数检测
	if sts.Spec.Replicas != nil && *sts.Spec.Replicas != mysqlCluster.Spec.Replicas {
		logger.Info("检测到活跃副本数与预期不符", "current", *sts.Spec.Replicas, "desired", mysqlCluster.Spec.Replicas)
		// 修复副本数不一致的情况
		sts.Spec.Replicas = &mysqlCluster.Spec.Replicas
		needUpdate = true
	}

	// 镜像检测
	// 检测容器是否存在
	if len(sts.Spec.Template.Spec.Containers) > 0 {
		currentImage := sts.Spec.Template.Spec.Containers[0].Image
		desiredImage := mysqlCluster.Spec.Image
		if currentImage != desiredImage {
			logger.Info("检测到镜像版本不一致", "current", currentImage, "desired", desiredImage)
			sts.Spec.Template.Spec.Containers[0].Image = desiredImage
			needUpdate = true
		}
	}

	// SVC 检测（暂时不需要检测）
	// 以后 CR 里面加入了比如 CustomPort int32 允许用户自定义 MySQL 的端口，才需要去比对并更新 Service 的 Port 配置。

	// 如果needUpdate == true
	// 则说明需要Kubernetes Api执行Update动作
	if needUpdate {
		if err := r.Update(ctx, &sts); err != nil {
			logger.Error(err, "更新 StatefulSet 失败")

			return ctrl.Result{}, err //更新失败，重试
		}
		logger.Info("更新StatefulSet成功")
		// 成功更新后，当前调谐函数结束。更新动作会触发 K8s 内部状态变化，稍后会进入下一次调谐函数
		return ctrl.Result{}, nil
	}

	// 6. 更新 MySQLCluster 的 Phase 状态
	var newPhase mysqlv1.MySQLClusterPhase

	if sts.Status.ReadyReplicas == mysqlCluster.Spec.Replicas {
		// 如果就绪的Pod数量等于期望数量，那就是正常运行
		newPhase = mysqlv1.PhaseRunning
	} else {
		// 否则就是正在创建中
		newPhase = mysqlv1.PhaseCreating
	}

	// 如果当前状态和我们计算出的新状态不一样，我们就更新 CR 的状态字段
	if mysqlCluster.Status.Phase != newPhase {
		mysqlCluster.Status.Phase = newPhase

		// 调用子资源更新的安全接口更新
		if err := r.Status().Update(ctx, &mysqlCluster); err != nil {
			logger.Error(err, "维护 MySQLCluster 状态失败")
			return ctrl.Result{}, err
		}
		logger.Info("成功维护MySQLCluster状态", "newPhase", newPhase)
	}

	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *MySQLClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&mysqlv1.MySQLCluster{}).
		Owns(&appsv1.StatefulSet{}).
		Owns(&corev1.Service{}).
		Named("mysqlcluster").
		Complete(r)
}

// 构造StatefulSet 对象
func (r *MySQLClusterReconciler) buildStatefulSet(cluster *mysqlv1.MySQLCluster) (*appsv1.StatefulSet, error) {
	// 定义 Pod 上的 Label，这是用来将 StatefulSet 和对应的 Pod 关联起来的纽带
	labels := map[string]string{
		"app":     "mysql-cluster",
		"cr-name": cluster.Name,
	}

	// 1. 组装Pod 模板
	podTemplate := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels: labels,
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "mysql",
					// 注入crds中期望的Image
					Image: cluster.Spec.Image,
					Ports: []corev1.ContainerPort{
						{
							Name:          "mysql-port",
							ContainerPort: 3306,
							Protocol:      corev1.ProtocolTCP,
						},
					},
					VolumeMounts: []corev1.VolumeMount{
						{
							Name:      "data",
							MountPath: "/var/lib/mysql",
						},
					},
					Env: []corev1.EnvVar{
						{
							Name: "MYSQL_ROOT_PASSWORD",
							ValueFrom: &corev1.EnvVarSource{
								SecretKeyRef: cluster.Spec.RootPasswordSecret,
							},
						},
					},
				},
			},
		},
	}

	// 2. 组装最终的StatefulSet
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cluster.Name,
			Namespace: cluster.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas: &cluster.Spec.Replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: labels,
			},
			ServiceName: cluster.Name,
			Template:    podTemplate,
			// PVC模板
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "data",
					},
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
						StorageClassName: cluster.Spec.StorageClassName,
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse(cluster.Spec.StorageSize),
							},
						},
					},
				},
			},
		},
	}

	// 3. 绑定OwnerReference：设定归属权
	// 告诉 K8s，这个 StatefulSet 是被谁（哪个 MySQLCluster CR）创建的。
	// 这样，在用户使用 kubectl delete mysqlcluster xx 的时候，K8s 的GC就会自动把这个 StatefulSet 一起删掉
	if err := ctrl.SetControllerReference(cluster, sts, r.Scheme); err != nil {
		return nil, err
	}

	return sts, nil
}

// 构造Headless Service对象
func (r *MySQLClusterReconciler) buildHeadlessService(cluster *mysqlv1.MySQLCluster) (*corev1.Service, error) {
	labels := map[string]string{
		"app":     "mysql-cluster",
		"cr-name": cluster.Name,
	}

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cluster.Name,
			Namespace: cluster.Namespace,
			Labels:    labels,
		},
		Spec: corev1.ServiceSpec{
			Selector: labels,
			Ports: []corev1.ServicePort{
				{
					Name:     "mysql",
					Protocol: corev1.ProtocolTCP,
					Port:     3306,
				},
			},
			ClusterIP: "None",
		},
	}

	if err := ctrl.SetControllerReference(cluster, svc, r.Scheme); err != nil {
		return nil, err
	}

	return svc, nil
}
